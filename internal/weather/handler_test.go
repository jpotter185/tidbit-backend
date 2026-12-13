package weather

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func validResponse() openMeteoResponse {
	hourly := make([]float64, 24)
	return openMeteoResponse{
		UtcOffsetSeconds: -14400,
		Current: openMeteoCurrent{
			Time:        "2026-07-19T21:00",
			Temperature: 70.6,
			Humidity:    51,
		},
		Daily: openMeteoDaily{
			MaxTemp: []float64{80.5},
			MinTemp: []float64{66.2},
		},
		Hourly: openMeteoHourly{
			UVIndex:           hourly,
			PrecipProbability: hourly,
		},
	}
}

func TestParseResponseValid(t *testing.T) {
	resp, err := parseResponse(validResponse())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 70.6 and 80.5 round to 71 and 81; truncation would give 70 and 80.
	if resp.CurrentTemperature != 71 || resp.MinTemp != 66 || resp.MaxTemp != 81 || resp.TZOffset != -4 {
		t.Errorf("unexpected response: %+v", resp)
	}
}

func TestParseResponseMalformed(t *testing.T) {
	cases := map[string]func(*openMeteoResponse){
		"empty body":       func(r *openMeteoResponse) { *r = openMeteoResponse{} },
		"short time":       func(r *openMeteoResponse) { r.Current.Time = "2026-07-19" },
		"non-numeric hour": func(r *openMeteoResponse) { r.Current.Time = "2026-07-19Txx:00" },
		"empty daily":      func(r *openMeteoResponse) { r.Daily = openMeteoDaily{} },
		"short hourly":     func(r *openMeteoResponse) { r.Hourly.UVIndex = r.Hourly.UVIndex[:2] },
		"empty hourly":     func(r *openMeteoResponse) { r.Hourly = openMeteoHourly{} },
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			raw := validResponse()
			mutate(&raw)
			if _, err := parseResponse(raw); err == nil {
				t.Error("expected error, got nil")
			}
		})
	}
}

// testClient returns a client pointed at srv with short timeouts.
func testClient(srv *httptest.Server) *WeatherClient {
	w := NewWeatherClient()
	w.BaseURL = srv.URL
	w.HTTPClient = srv.Client()
	w.totalTimeout = 300 * time.Millisecond
	w.attemptTimeout = 100 * time.Millisecond
	w.retryDelay = time.Millisecond
	return w
}

func writeValid(t *testing.T, rw http.ResponseWriter) {
	raw := map[string]any{
		"utc_offset_seconds": -14400,
		"current":            map[string]any{"time": "2026-07-19T21:00", "temperature_2m": 70.6, "relative_humidity_2m": 51},
		"daily":              map[string]any{"temperature_2m_max": []float64{80.5}, "temperature_2m_min": []float64{66.2}},
		"hourly":             map[string]any{"uv_index": make([]float64, 24), "precipitation_probability": make([]float64, 24)},
	}
	if err := json.NewEncoder(rw).Encode(raw); err != nil {
		t.Error(err)
	}
}

var nyc = WeatherRequest{Latitude: 40.7, Longitude: -74.0}

func assertNoURL(t *testing.T, err error) {
	t.Helper()
	if strings.Contains(err.Error(), "latitude=") || strings.Contains(err.Error(), "longitude=") || strings.Contains(err.Error(), "http") {
		t.Errorf("error leaks upstream URL: %q", err)
	}
}

func TestGetWeatherUpstream503(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		rw.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	_, err := testClient(srv).GetWeather(context.Background(), nyc)
	if err == nil {
		t.Fatal("expected error")
	}
	if got := StatusCode(err); got != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", got)
	}
	if err.Error() != "unexpected status from open-meteo: 503" {
		t.Errorf("error = %q", err)
	}
	if calls.Load() != maxAttempts {
		t.Errorf("calls = %d, want %d", calls.Load(), maxAttempts)
	}
	assertNoURL(t, err)
}

func TestGetWeatherUpstream400NotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		rw.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	_, err := testClient(srv).GetWeather(context.Background(), nyc)
	if StatusCode(err) != http.StatusBadGateway || err.Error() != "unexpected status from open-meteo: 400" {
		t.Errorf("err = %v (status %d)", err, StatusCode(err))
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1", calls.Load())
	}
}

func TestGetWeatherUpstream429Retried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		rw.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	testClient(srv).GetWeather(context.Background(), nyc)
	if calls.Load() != maxAttempts {
		t.Errorf("calls = %d, want %d", calls.Load(), maxAttempts)
	}
}

func TestGetWeatherHangHonoursDeadline(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	w := testClient(srv)
	start := time.Now()
	_, err := w.GetWeather(context.Background(), nyc)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected error")
	}
	if elapsed > w.totalTimeout+200*time.Millisecond {
		t.Errorf("took %s, overall deadline is %s", elapsed, w.totalTimeout)
	}
	if StatusCode(err) != http.StatusGatewayTimeout || err.Error() != "failed to call open-meteo: timeout" {
		t.Errorf("err = %q (status %d)", err, StatusCode(err))
	}
	assertNoURL(t, err)
}

func TestGetWeatherUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	w := testClient(srv)
	srv.Close()

	_, err := w.GetWeather(context.Background(), nyc)
	if err == nil {
		t.Fatal("expected error")
	}
	if StatusCode(err) != http.StatusGatewayTimeout || !strings.HasPrefix(err.Error(), "failed to call open-meteo: ") {
		t.Errorf("err = %q (status %d)", err, StatusCode(err))
	}
	assertNoURL(t, err)
}

func TestGetWeatherServesStaleCache(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeValid(t, rw)
	}))
	defer srv.Close()

	w := testClient(srv)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return now }

	fresh, err := w.GetWeather(context.Background(), nyc)
	if err != nil {
		t.Fatalf("fresh: %v", err)
	}
	if fresh.Stale || fresh.AgeSeconds != 0 {
		t.Errorf("fresh response marked stale: %+v", fresh)
	}
	b, _ := json.Marshal(fresh)
	if strings.Contains(string(b), "stale") || strings.Contains(string(b), "age_seconds") {
		t.Errorf("fresh JSON shape changed: %s", b)
	}
	fresh.CurrentTemperature = 999 // caller mutation (sensor override) must not reach the cache

	fail.Store(true)
	now = now.Add(90 * time.Minute)
	stale, err := w.GetWeather(context.Background(), nyc)
	if err != nil {
		t.Fatalf("stale: %v", err)
	}
	if !stale.Stale || stale.AgeSeconds != 5400 || stale.CurrentTemperature != 71 {
		t.Errorf("unexpected stale response: %+v", stale)
	}

	// Other coordinates have no cache.
	if _, err := w.GetWeather(context.Background(), WeatherRequest{Latitude: 1, Longitude: 2}); StatusCode(err) != http.StatusBadGateway {
		t.Errorf("uncached coords: err = %v", err)
	}

	// Too old: error.
	now = now.Add(31 * time.Minute)
	if _, err := w.GetWeather(context.Background(), nyc); StatusCode(err) != http.StatusBadGateway {
		t.Errorf("expired cache: err = %v", err)
	}
}

func TestStatusCodeInternal(t *testing.T) {
	if StatusCode(errors.New("boom")) != http.StatusInternalServerError {
		t.Error("plain error should map to 500")
	}
}
