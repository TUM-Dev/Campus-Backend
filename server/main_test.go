package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/TUM-Dev/Campus-Backend/server/admin"
	log "github.com/sirupsen/logrus"
	"github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func TestHealthHandler(t *testing.T) {
	t.Run("nil db returns 503", func(t *testing.T) {
		rec := httptest.NewRecorder()
		healthHandler(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	})

	t.Run("healthy db returns 200", func(t *testing.T) {
		sqlDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
		require.NoError(t, err)
		t.Cleanup(func() { _ = sqlDB.Close() })
		mock.ExpectPing() // gorm.Open ping
		mock.ExpectPing() // healthHandler ping

		db, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}), &gorm.Config{})
		require.NoError(t, err)

		rec := httptest.NewRecorder()
		healthHandler(db).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "healthy", rec.Body.String())
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("unhealthy db returns 503", func(t *testing.T) {
		sqlDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
		require.NoError(t, err)
		t.Cleanup(func() { _ = sqlDB.Close() })
		mock.ExpectPing() // gorm.Open ping
		mock.ExpectPing().WillReturnError(errors.New("db down"))

		db, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}), &gorm.Config{})
		require.NoError(t, err)

		rec := httptest.NewRecorder()
		healthHandler(db).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestPanicRecoveryInterceptors(t *testing.T) {
	t.Run("unary panic becomes Internal error", func(t *testing.T) {
		resp, err := UnaryPanicRecovery(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/api.Campus/Test"}, func(context.Context, any) (any, error) {
			panic("boom")
		})
		require.Nil(t, resp)
		require.Equal(t, codes.Internal, status.Code(err))
	})

	t.Run("stream panic becomes Internal error", func(t *testing.T) {
		err := StreamPanicRecovery(nil, nil, &grpc.StreamServerInfo{FullMethod: "/api.Campus/Test"}, func(any, grpc.ServerStream) error {
			panic("stream boom")
		})
		require.Equal(t, codes.Internal, status.Code(err))
	})
}

func TestStreamRequestLoggerLevels(t *testing.T) {
	hook := test.NewGlobal()
	t.Cleanup(hook.Reset)

	err := StreamRequestLogger(nil, nil, &grpc.StreamServerInfo{FullMethod: "/api.Campus/CreateFeedback"}, func(any, grpc.ServerStream) error {
		return nil
	})
	require.NoError(t, err)
	require.NotNil(t, hook.LastEntry())
	require.Equal(t, log.InfoLevel, hook.LastEntry().Level)

	hook.Reset()
	expectedErr := status.Error(codes.InvalidArgument, "bad input")
	err = StreamRequestLogger(nil, nil, &grpc.StreamServerInfo{FullMethod: "/api.Campus/CreateFeedback"}, func(any, grpc.ServerStream) error {
		return expectedErr
	})
	require.Equal(t, expectedErr, err)
	require.NotNil(t, hook.LastEntry())
	require.Equal(t, log.WarnLevel, hook.LastEntry().Level)
}

func TestPublicFilesHandler(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "events", "3f2a9c41d0b84e6f9a17c25e8b0d4f63"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "events", "3f2a9c41d0b84e6f9a17c25e8b0d4f63", "thumb-500.jpg"), []byte("jpeg"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "rating"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "rating", "photo.jpg"), []byte("private"), 0o644))
	files := publicFilesHandler(root)

	t.Run("serves event thumbnails to NavigaTUM", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://api.tum.app/files/events/3f2a9c41d0b84e6f9a17c25e8b0d4f63/thumb-500.jpg", nil)
		req.Header.Set("Origin", "https://nav.tum.de")
		rec := httptest.NewRecorder()

		files.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "jpeg", rec.Body.String())
		require.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
	})
	t.Run("hides rating photos", func(t *testing.T) {
		rec := httptest.NewRecorder()

		files.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://api.tum.app/files/rating/photo.jpg", nil))

		require.Equal(t, http.StatusNotFound, rec.Code)
	})
}

func TestRootHandlerHostRouting(t *testing.T) {
	apiMux := http.NewServeMux()
	apiMux.Handle("/{$}", http.RedirectHandler("/swagger/", http.StatusTemporaryRedirect))
	apiMux.HandleFunc("/v1/ping", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("api")) })
	apiMux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("metrics")) })
	filesHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("file:" + r.URL.Path)) })
	apiMux.Handle("/files/", filesHandler)

	uiHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch admin.NormalizeHost(r.Host) {
		case "admin.tum.app":
			if r.URL.Path == "/" || r.URL.Path == "/events" {
				_, _ = w.Write([]byte("admin:" + r.URL.Path))
				return
			}
		case "clubs.tum.app":
			if r.URL.Path == "/" || r.URL.Path == "/login" {
				_, _ = w.Write([]byte("clubs:" + r.URL.Path))
				return
			}
		}
		http.NotFound(w, r)
	})

	root := newRootHandler(apiMux, filesHandler, admin.Config{
		BaseURL:      "https://admin.tum.app",
		ClubsBaseURL: "https://clubs.tum.app",
	}, uiHandler)

	do := func(method, rawURL string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, httptest.NewRequest(method, rawURL, nil))
		return rec
	}

	// API host serves API/Swagger/files/metrics and returns 404 for UI paths.
	rootAPI := do(http.MethodGet, "https://api.tum.app/")
	require.Equal(t, http.StatusTemporaryRedirect, rootAPI.Code)
	require.Equal(t, "/swagger/", rootAPI.Header().Get("Location"))
	require.Equal(t, "api", do(http.MethodGet, "https://api.tum.app/v1/ping").Body.String())
	require.Equal(t, "file:/files/logo.png", do(http.MethodGet, "https://api.tum.app/files/logo.png").Body.String())
	for _, uiPath := range []string{"/admin", "/admin/", "/admin/login", "/clubs", "/clubs/", "/login", "/events"} {
		require.Equal(t, http.StatusNotFound, do(http.MethodGet, "https://api.tum.app"+uiPath).Code, uiPath)
	}

	// Admin host serves admin UI and /files/ (GET only), and blocks API/metrics.
	require.Equal(t, "admin:/", do(http.MethodGet, "https://admin.tum.app/").Body.String())
	require.Equal(t, "admin:/events", do(http.MethodGet, "https://ADMIN.TUM.APP:443/events").Body.String())
	require.Equal(t, "file:/files/logo.png", do(http.MethodGet, "https://admin.tum.app/files/logo.png").Body.String())
	require.Equal(t, http.StatusNotFound, do(http.MethodPost, "https://admin.tum.app/files/logo.png").Code)
	for _, blocked := range []string{"/v1/ping", "/metrics", "/swagger/"} {
		require.Equal(t, http.StatusNotFound, do(http.MethodGet, "https://admin.tum.app"+blocked).Code, blocked)
	}

	// Clubs host serves clubs UI and /files/, and blocks API/metrics/admin routes.
	require.Equal(t, "clubs:/", do(http.MethodGet, "https://clubs.tum.app/").Body.String())
	require.Equal(t, "clubs:/login", do(http.MethodGet, "https://clubs.tum.app:443/login").Body.String())
	require.Equal(t, "file:/files/poster.jpg", do(http.MethodGet, "https://clubs.tum.app/files/poster.jpg").Body.String())
	for _, blocked := range []string{"/v1/ping", "/metrics", "/events"} {
		require.Equal(t, http.StatusNotFound, do(http.MethodGet, "https://clubs.tum.app"+blocked).Code, blocked)
	}

	// Unconfigured admin/clubs falls back directly to apiMux.
	unconfigured := newRootHandler(apiMux, filesHandler, admin.Config{}, uiHandler)
	rec := httptest.NewRecorder()
	unconfigured.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://admin.tum.app/", nil))
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
}
