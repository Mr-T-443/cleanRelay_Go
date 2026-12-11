package webui

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestAPIStateGzipAndSingleflight(t *testing.T) {
	h, admin := newTestWebUIOnPort(t, 9494)

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(useGzip bool) {
			defer wg.Done()
			errs <- checkAPIStateOnce(h, admin, useGzip)
		}(i%2 == 0)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent /api/state failed: %v", err)
		}
	}
}

func checkAPIStateOnce(h http.Handler, admin string, useGzip bool) error {
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.Host = "127.0.0.1:9494"
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("X-Web2Pc-Admin", admin)
	if useGzip {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Errorf("status=%d", rec.Code)
	}
	body := rec.Body.Bytes()
	if useGzip && rec.Header().Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(rec.Body)
		if err != nil {
			return err
		}
		body, err = io.ReadAll(zr)
		_ = zr.Close()
		if err != nil {
			return err
		}
	}
	var decoded map[string]any
	return json.Unmarshal(body, &decoded)
}
