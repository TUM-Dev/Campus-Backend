package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func pushTestCredential(t *testing.T, name string) (context.Context, string) {
	t.Helper()
	secret := sha256.Sum256([]byte(name))
	id := sha256.Sum256(secret[:])
	auth := "Bearer " + hex.EncodeToString(secret[:])
	return metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", auth)), hex.EncodeToString(id[:])
}

func TestPushRegistrationThroughGateway(t *testing.T) {
	mux := runtime.NewServeMux()
	db := utils.SetupTestContainer(t.Context(), t)
	require.NoError(t, pb.RegisterCampusHandlerServer(t.Context(), mux, New(db)))

	// Known SHA-256 vector for the 32 bytes 0x00 through 0x1f.
	const id = "630dcd2966c4336691125448bbb25b4ff412a49c732db2c8abc1b8581bd710dd"
	const secret = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	body := `{"device_id":"` + id + `","public_key":"","device_type":"ANDROID","fcm_token":"fake-token"}`
	req := httptest.NewRequest(http.MethodPost, "/device", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"deviceId":"`+id+`"}`, rec.Body.String())

	var stored model.PushDevice
	require.NoError(t, db.First(&stored, "device_id = ?", id).Error)
	require.Equal(t, "fake-token", stored.FCMToken)
	require.Equal(t, "android", stored.DeviceType)
}

func TestPushOwnership(t *testing.T) {
	owner, id := pushTestCredential(t, "owner")
	other, _ := pushTestCredential(t, "other")
	db := utils.SetupTestContainer(t.Context(), t)
	server := CampusServer{db: db}
	_, err := server.CreateDevice(owner, &pb.CreateDeviceRequest{DeviceId: id, FcmToken: "original"})
	require.NoError(t, err)
	prefs, err := server.UpdatePushPreferences(owner, &pb.UpdatePushPreferencesRequest{DeviceId: id, NotifyItStatus: true})
	require.NoError(t, err)

	for _, tc := range []struct {
		name       string
		ctx        context.Context
		code       codes.Code
		httpStatus int
	}{
		{"missing", t.Context(), codes.Unauthenticated, 401},
		{"telemetry only", metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-device-id", id)), codes.Unauthenticated, 401},
		{"malformed", metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+strings.Repeat("x", 64))), codes.Unauthenticated, 401},
		{"ambiguous", metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+id, "authorization", "Bearer "+id)), codes.Unauthenticated, 401},
		{"other installation", other, codes.PermissionDenied, 403},
		{"public ID as secret", metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+id)), codes.PermissionDenied, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := server.CreateDevice(tc.ctx, &pb.CreateDeviceRequest{DeviceId: id, FcmToken: "replacement"})
			require.Equal(t, tc.code, status.Code(err))
			require.Equal(t, tc.httpStatus, utils.GrpcErrorToWebError(err).StatusCode)
			_, err = server.GetPushPreferences(tc.ctx, &pb.GetPushPreferencesRequest{DeviceId: id})
			require.Equal(t, tc.code, status.Code(err))
			_, err = server.UpdatePushPreferences(tc.ctx, &pb.UpdatePushPreferencesRequest{DeviceId: id})
			require.Equal(t, tc.code, status.Code(err))
			_, err = server.DeleteDevice(tc.ctx, &pb.DeleteDeviceRequest{DeviceId: id})
			require.Equal(t, tc.code, status.Code(err))
		})
	}
	got, err := server.GetPushPreferences(owner, &pb.GetPushPreferencesRequest{DeviceId: id})
	require.NoError(t, err)
	require.Equal(t, prefs, got)
	var stored model.PushDevice
	require.NoError(t, db.First(&stored, "device_id = ?", id).Error)
	require.Equal(t, "original", stored.FCMToken)
}

func TestPushTokenBelongsToOneInstallation(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	server := CampusServer{db: db}
	first, id := pushTestCredential(t, "first")
	second, otherID := pushTestCredential(t, "second")
	register := func(ctx context.Context, deviceID, token string) error {
		_, err := server.CreateDevice(ctx, &pb.CreateDeviceRequest{DeviceId: deviceID, FcmToken: token, DeviceType: pb.DeviceType_ANDROID})
		return err
	}
	const token = "Test-FCM-Token"
	require.NoError(t, register(first, id, token))
	require.NoError(t, register(first, id, token))
	_, err := server.CreateDevice(second, &pb.CreateDeviceRequest{DeviceId: otherID, PublicKey: token})
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	require.Equal(t, 409, utils.GrpcErrorToWebError(err).StatusCode)
	require.NotContains(t, err.Error(), token)
	var count int64
	require.NoError(t, db.Model(&model.PushDevice{}).Count(&count).Error)
	require.EqualValues(t, 1, count)

	// A token is case sensitive. A conflicting refresh must preserve both rows.
	require.NoError(t, register(second, otherID, strings.ToLower(token)))
	require.Equal(t, codes.AlreadyExists, status.Code(register(second, otherID, token)))
	var devices []model.PushDevice
	require.NoError(t, db.Find(&devices).Error)
	got := map[string]string{}
	for _, device := range devices {
		got[device.DeviceID] = device.FCMToken
		require.Equal(t, "android", device.DeviceType)
	}
	require.Equal(t, map[string]string{id: token, otherID: strings.ToLower(token)}, got)
	require.NoError(t, register(first, id, "rotated"))
	require.NoError(t, register(second, otherID, token))
}

func TestConcurrentPushRegistrationsShareNoToken(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	server := CampusServer{db: db}
	start := make(chan struct{})
	results := make(chan codes.Code, 2)
	for _, name := range []string{"first", "second"} {
		ctx, id := pushTestCredential(t, name)
		go func() {
			<-start
			_, err := server.CreateDevice(ctx, &pb.CreateDeviceRequest{DeviceId: id, FcmToken: "same-token"})
			results <- status.Code(err)
		}()
	}
	close(start)
	require.ElementsMatch(t, []codes.Code{codes.OK, codes.AlreadyExists}, []codes.Code{<-results, <-results})
	var count int64
	require.NoError(t, db.Model(&model.PushDevice{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

func TestPushDeviceAndPreferencesLifecycle(t *testing.T) {
	ctx, id := pushTestCredential(t, "owner")
	db := utils.SetupTestContainer(ctx, t)
	server := CampusServer{db: db}

	// Updating preferences before registering device returns NotFound.
	_, err := server.UpdatePushPreferences(ctx, &pb.UpdatePushPreferencesRequest{DeviceId: id})
	require.Equal(t, codes.NotFound, status.Code(err))

	// Register device via CreateDevice (supports fcm_token or legacy public_key).
	created, err := server.CreateDevice(ctx, &pb.CreateDeviceRequest{
		DeviceId:   id,
		DeviceType: pb.DeviceType_IOS,
		FcmToken:   "fcm-token-1",
	})
	require.NoError(t, err)
	require.Equal(t, id, created.DeviceId)

	// Re-registering updates the token cleanly.
	_, err = server.CreateDevice(ctx, &pb.CreateDeviceRequest{
		DeviceId:   id,
		DeviceType: pb.DeviceType_IOS,
		FcmToken:   "fcm-token-2",
	})
	require.NoError(t, err)
	var stored model.PushDevice
	require.NoError(t, db.First(&stored, "device_id = ?", id).Error)
	require.Equal(t, "fcm-token-2", stored.FCMToken)

	// A blank or missing selection cannot opt a device into every canteen.
	for _, ids := range [][]string{nil, {" ", ""}} {
		_, err = server.UpdatePushPreferences(ctx, &pb.UpdatePushPreferencesRequest{
			DeviceId: id, NotifyFavoriteDishes: true, CanteenIds: ids,
		})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}
	itOnly, err := server.UpdatePushPreferences(ctx, &pb.UpdatePushPreferencesRequest{
		DeviceId: id, NotifyItStatus: true,
	})
	require.NoError(t, err)
	require.False(t, itOnly.NotifyItRecovery)

	// Update and read push preferences.
	updated, err := server.UpdatePushPreferences(ctx, &pb.UpdatePushPreferencesRequest{
		DeviceId:             id,
		CanteenIds:           []string{"MENSA_GARCHING", "mensa-garching"},
		FavoriteDishes:       []string{"Kaiserschmarrn", "  Currywurst  "},
		DietaryLabels:        []string{"vegan"},
		NotifyFavoriteDishes: true,
		NotifyItStatus:       true,
		NotifyItRecovery:     true,
		Language:             pb.Language_German,
	})
	require.NoError(t, err)
	require.Equal(t, []string{"mensa-garching"}, updated.CanteenIds)
	require.Equal(t, []string{"Kaiserschmarrn", "Currywurst"}, updated.FavoriteDishes)
	require.Equal(t, []string{"VEGAN"}, updated.DietaryLabels)
	require.True(t, updated.NotifyFavoriteDishes)
	require.True(t, updated.NotifyItStatus)
	require.True(t, updated.NotifyItRecovery)
	require.Equal(t, pb.Language_German, updated.Language)

	loaded, err := server.GetPushPreferences(ctx, &pb.GetPushPreferencesRequest{DeviceId: id})
	require.NoError(t, err)
	require.Equal(t, updated, loaded)

	disabled, err := server.UpdatePushPreferences(ctx, &pb.UpdatePushPreferencesRequest{
		DeviceId: id, NotifyItRecovery: true,
	})
	require.NoError(t, err)
	require.False(t, disabled.NotifyItRecovery)
	loaded, err = server.GetPushPreferences(ctx, &pb.GetPushPreferencesRequest{DeviceId: id})
	require.NoError(t, err)
	require.False(t, loaded.NotifyItRecovery)

	// DeleteDevice removes device and cascades to push_preferences.
	_, err = server.DeleteDevice(ctx, &pb.DeleteDeviceRequest{DeviceId: id, DeviceType: pb.DeviceType_IOS})
	require.NoError(t, err)
	_, err = server.GetPushPreferences(ctx, &pb.GetPushPreferencesRequest{DeviceId: id})
	require.Equal(t, codes.NotFound, status.Code(err))
}

func TestTopRatedDishesDietaryAndPriceFilters(t *testing.T) {
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)
	server := CampusServer{db: db}

	canteen := model.Canteen{Name: "MENSA_GARCHING"}
	require.NoError(t, db.Create(&canteen).Error)

	for _, entry := range []struct {
		name, labels string
		price        null.Int
	}{
		{"Linsen Dal", "VEGAN,GLUTEN", null.IntFrom(320)},
		{"Truffle Bowl", "VEGAN", null.IntFrom(650)},
		{"Schnitzel", "MEAT", null.IntFrom(350)},
		{"Pasta by weight", "VEGAN", null.Int{}},
	} {
		d := model.Dish{Name: entry.name, Type: "main", CanteenID: canteen.CanteenID}
		require.NoError(t, db.Create(&d).Error)
		require.NoError(t, db.Create(&model.DishesOfTheWeek{
			DishID: d.Dish, Year: 2026, Week: 45, Day: 2,
			Labels: null.StringFrom(entry.labels), PriceStudentCents: entry.price,
		}).Error)
		require.NoError(t, db.Create(&model.DishRating{DishID: d.Dish, Points: 5, Status: model.RatingStatusVisible}).Error)
		if d.Name == "Linsen Dal" {
			require.NoError(t, db.Create(&model.DishesOfTheWeek{
				DishID: d.Dish, Year: 2026, Week: 46, Day: 2,
				Labels: null.StringFrom("VEGETARIAN"), PriceStudentCents: null.IntFrom(520),
			}).Error)
		}
	}

	reply, err := server.ListTopRatedDishes(ctx, &pb.ListTopRatedDishesRequest{
		Year:                 2026,
		Week:                 45,
		Day:                  2,
		RequiredLabels:       []string{"vegan"},
		MaxPriceStudentCents: 400,
	})
	require.NoError(t, err)
	require.Len(t, reply.Dishes, 1)
	require.Equal(t, "Linsen Dal", reply.Dishes[0].Dish)
	require.Equal(t, int32(320), reply.Dishes[0].PriceStudentCents)
	require.Equal(t, []string{"VEGAN", "GLUTEN"}, reply.Dishes[0].Labels)

	// Without a cap, dishes sold by weight remain eligible for dietary filters.
	uncapped, err := server.ListTopRatedDishes(ctx, &pb.ListTopRatedDishesRequest{
		Year: 2026, Week: 45, Day: 2, RequiredLabels: []string{"vegan"},
	})
	require.NoError(t, err)
	prices := map[string]int32{}
	for _, dish := range uncapped.Dishes {
		prices[dish.Dish] = dish.PriceStudentCents
	}
	require.Equal(t, map[string]int32{"Linsen Dal": 320, "Truffle Bowl": 650, "Pasta by weight": 0}, prices)

	next, err := server.ListTopRatedDishes(ctx, &pb.ListTopRatedDishesRequest{
		Year: 2026, Week: 46, Day: 2, MaxPriceStudentCents: 400,
	})
	require.NoError(t, err)
	require.Empty(t, next.Dishes)

	summaries, err := server.ListDishRatingSummaries(ctx, &pb.ListDishRatingSummariesRequest{
		CanteenId: "mensa-garching", Year: 2026, Week: 46, Day: 2,
	})
	require.NoError(t, err)
	require.Len(t, summaries.Summaries, 1)
	require.Equal(t, []string{"VEGETARIAN"}, summaries.Summaries[0].Labels)
	require.EqualValues(t, 520, summaries.Summaries[0].PriceStudentCents)

	// A name alone does not select a particular serving date.
	byName, err := server.ListDishRatingSummaries(ctx, &pb.ListDishRatingSummariesRequest{
		CanteenId: "mensa-garching", Dishes: []string{"Linsen Dal"},
	})
	require.NoError(t, err)
	require.Len(t, byName.Summaries, 1)
	require.Empty(t, byName.Summaries[0].Labels)
	require.Zero(t, byName.Summaries[0].PriceStudentCents)
}
