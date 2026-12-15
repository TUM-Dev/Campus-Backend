package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/go-sql-driver/mysql"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// deviceBuffer stores all recent device calls in a buffer and flushes them to the database periodically
type deviceBuffer struct {
	lock    sync.Mutex
	devices map[string]*model.Device // key is uuid
}

func newDeviceBuffer() *deviceBuffer {
	return &deviceBuffer{
		lock:    sync.Mutex{},
		devices: make(map[string]*model.Device),
	}
}

const FlushingInterval = time.Minute

func (s *CampusServer) RunDeviceFlusher() error {
	for {
		time.Sleep(FlushingInterval)
		if err := s.deviceBuf.flush(s.db); err != nil {
			log.WithError(err).Error("Error flushing device buffer")
		}
	}
}

func (b *deviceBuffer) add(deviceID string, method string, osVersion string, appVersion string) {
	b.lock.Lock()
	defer b.lock.Unlock()
	if existing, exists := b.devices[deviceID]; exists {
		existing.Counter++
		existing.LastAccess = time.Now()
		existing.LastAPI = method
		existing.OsVersion = osVersion
		existing.AppVersion = appVersion
	} else {
		b.devices[deviceID] = &model.Device{
			UUID:       deviceID,
			LastAccess: time.Now(),
			LastAPI:    method,
			OsVersion:  osVersion,
			AppVersion: appVersion,
			Counter:    1,
		}
	}
}

// flush writes all buffered devices to the database without holding the mutex across DB I/O.
func (b *deviceBuffer) flush(tx *gorm.DB) error {
	b.lock.Lock()
	if len(b.devices) == 0 {
		b.lock.Unlock()
		return nil
	}
	devices := make([]*model.Device, 0, len(b.devices))
	for _, device := range b.devices {
		devices = append(devices, device)
	}
	b.devices = make(map[string]*model.Device)
	b.lock.Unlock()

	err := tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "uuid"}},
		DoUpdates: clause.Assignments(map[string]any{
			"lastApi":    gorm.Expr("VALUES(lastApi)"),
			"lastAccess": gorm.Expr("VALUES(lastAccess)"),
			"osVersion":  gorm.Expr("VALUES(osVersion)"),
			"appVersion": gorm.Expr("VALUES(appVersion)"),
			"counter":    gorm.Expr("counter + VALUES(counter)"),
		}),
	}).Create(devices).Error
	if err != nil {
		log.WithError(err).Error("failed to flush device buffer")
		return err
	}
	return nil
}

// checkDevice records the calling device (x-device-id, x-os-version and
// x-app-version metadata) together with the called method in the device
// buffer, which is periodically flushed to the devices table.
// It does not authenticate or reject devices.
func (s *CampusServer) checkDevice(ctx context.Context) error {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return status.Error(codes.Internal, "can't extract metadata from request")
	}

	method, ok := grpc.Method(ctx)
	if !ok {
		method = "unknown"
	}

	s.deviceBuf.add(
		firstOrUnknown(md, "x-device-id"),
		method,
		firstOrUnknown(md, "x-os-version"),
		firstOrUnknown(md, "x-app-version"),
	)
	return nil
}

// firstOrUnknown returns the first value of the metadata key, or "unknown" if it is missing or empty.
func firstOrUnknown(md metadata.MD, key string) string {
	if v := md.Get(key); len(v) > 0 && v[0] != "" {
		return v[0]
	}
	return "unknown"
}

func deviceTypeString(dt pb.DeviceType) (string, error) {
	switch dt {
	case pb.DeviceType_IOS:
		return "ios", nil
	case pb.DeviceType_ANDROID:
		return "android", nil
	case pb.DeviceType_WINDOWS:
		return "windows", nil
	default:
		return "", status.Error(codes.InvalidArgument, "invalid device type")
	}
}

// A push ID is the public SHA-256 digest of an installation secret. Verify
// it even on first registration so retries and token rotations use the same
// proof. The telemetry header x-device-id is unrelated and is never trusted.
func authorizePushDevice(ctx context.Context, deviceID string) error {
	auth := metadata.ValueFromIncomingContext(ctx, "authorization")
	if len(auth) != 1 {
		return status.Error(codes.Unauthenticated, "Expected one push bearer credential.")
	}
	scheme, token, ok := strings.Cut(auth[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || len(token) != 64 {
		return status.Error(codes.Unauthenticated, "Invalid push bearer credential.")
	}
	secret, err := hex.DecodeString(token)
	if err != nil {
		return status.Error(codes.Unauthenticated, "Invalid push bearer credential.")
	}
	id := sha256.Sum256(secret)
	if hex.EncodeToString(id[:]) != deviceID {
		return status.Error(codes.PermissionDenied, "Credential does not match push device.")
	}
	return nil
}

func (s *CampusServer) CreateDevice(ctx context.Context, req *pb.CreateDeviceRequest) (*pb.CreateDeviceReply, error) {
	s.recordDeviceIfPresent(ctx)
	if err := ValidateCreateDevice(req); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := authorizePushDevice(ctx, req.DeviceId); err != nil {
		return nil, err
	}
	dt, err := deviceTypeString(req.DeviceType)
	if err != nil {
		return nil, err
	}
	token := req.FcmToken
	if token == "" {
		token = req.PublicKey
	}
	if len(token) > 512 || strings.TrimSpace(token) != token {
		return nil, status.Error(codes.InvalidArgument, "Invalid FCM token.")
	}

	// MySQL ON DUPLICATE KEY UPDATE would also update a different device
	// when its FCM token conflicts. Scope updates to the authorized ID and
	// let the unique token index reject collisions, including concurrent ones.
	// Duplicate-key errors and SQL traces can include the token.
	db := s.db.WithContext(ctx).Session(&gorm.Session{Logger: logger.Discard})
	err = db.Where(map[string]any{"device_id": req.DeviceId}).
		Assign(map[string]any{"device_type": dt, "fcm_token": token, "updated_at": time.Now()}).
		FirstOrCreate(&model.PushDevice{}).Error
	if err != nil {
		var mysqlErr *mysql.MySQLError
		if errors.Is(err, gorm.ErrDuplicatedKey) || (errors.As(err, &mysqlErr) && mysqlErr.Number == 1062) {
			return nil, status.Error(codes.AlreadyExists, "Push registration already exists.")
		}
		log.Errorf("failed to register push device (%T)", err)
		return nil, status.Error(codes.Internal, "could not register device")
	}
	return &pb.CreateDeviceReply{DeviceId: req.DeviceId}, nil
}

func (s *CampusServer) DeleteDevice(ctx context.Context, req *pb.DeleteDeviceRequest) (*pb.DeleteDeviceReply, error) {
	s.recordDeviceIfPresent(ctx)
	if err := ValidateDeleteDevice(req); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := authorizePushDevice(ctx, req.DeviceId); err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Where("device_id = ?", req.DeviceId).Delete(&model.PushDevice{}).Error; err != nil {
		log.WithError(err).Error("failed to delete push device")
		return nil, status.Error(codes.Internal, "could not delete device")
	}
	return &pb.DeleteDeviceReply{DeviceId: req.DeviceId}, nil
}
