package utils

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/stretchr/testify/require"
)

func TestPublicReadCORS(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	h := PublicReadCORS(inner)

	serve := func(method, path string, header map[string]string) *httptest.ResponseRecorder {
		called = false
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Origin", "https://wiki.example.org")
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	t.Run("get", func(t *testing.T) {
		rec := serve(http.MethodGet, "/canteen/headCount/mensa-garching", nil)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
		require.Empty(t, rec.Header().Get("Access-Control-Allow-Credentials"))
	})

	t.Run("get error", func(t *testing.T) {
		rec := serve(http.MethodGet, "/missing", nil)
		require.Equal(t, http.StatusNotFound, rec.Code)
		require.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
	})

	t.Run("preflight", func(t *testing.T) {
		rec := serve(http.MethodOptions, "/canteen/headCount/mensa-garching", map[string]string{
			"Access-Control-Request-Method":  http.MethodGet,
			"Access-Control-Request-Headers": "x-device-id",
		})
		require.False(t, called, "preflight must not reach the gateway")
		require.Equal(t, http.StatusNoContent, rec.Code)
		require.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
		require.Equal(t, http.MethodGet, rec.Header().Get("Access-Control-Allow-Methods"))
		require.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Headers"))
	})

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			rec := serve(method, "/dish/rating/1", nil)
			require.True(t, called)
			require.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
		})
	}
}

func TestPublicReadCORSWithGateway(t *testing.T) {
	gw := runtime.NewServeMux(runtime.WithErrorHandler(
		func(_ context.Context, _ *runtime.ServeMux, _ runtime.Marshaler, w http.ResponseWriter, _ *http.Request, _ error) {
			w.WriteHeader(http.StatusNotFound)
		}))
	srv := httptest.NewServer(PublicReadCORS(gw))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodOptions, srv.URL+"/canteen/headCount/mensa-garching", nil)
	require.NoError(t, err)
	req.Header.Set("Origin", "https://wiki.example.org")
	req.Header.Set("Access-Control-Request-Method", http.MethodGet)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))

	resp, err = http.Get(srv.URL + "/does-not-exist")
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	require.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
}
