package weather

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

const (
	// totalTimeout caps how long one GetWeather call may spend on
	// Open-Meteo, across all attempts and backoff.
	totalTimeout = 10 * time.Second
	// attemptTimeout caps a single upstream request (headers and body).
	attemptTimeout = 4 * time.Second
	maxAttempts    = 3
	retryDelay     = 500 * time.Millisecond
	// maxStaleAge is how old a cached forecast may be and still be served
	// when Open-Meteo is failing.
	maxStaleAge = 2 * time.Hour
)

// Error is returned by GetWeather when no forecast can be served. Status is
// the HTTP status the API should answer with; the message never contains
// the upstream URL.
type Error struct {
	Status int
	Msg    string
	// upstreamStatus is Open-Meteo's HTTP status, if it replied non-200.
	upstreamStatus int
}

func (e *Error) Error() string { return e.Msg }

// StatusCode maps an error from GetWeather to an HTTP status: 502 for a bad
// upstream reply, 504 when Open-Meteo timed out or was unreachable, and 500
// for anything else.
func StatusCode(err error) int {
	var we *Error
	if errors.As(err, &we) {
		return we.Status
	}
	return http.StatusInternalServerError
}

func badGateway(format string, args ...any) *Error {
	return &Error{Status: http.StatusBadGateway, Msg: fmt.Sprintf(format, args...)}
}

type cachedForecast struct {
	resp      WeatherResponse
	fetchedAt time.Time
}

type WeatherClient struct {
	BaseURL    string
	HTTPClient *http.Client

	totalTimeout   time.Duration
	attemptTimeout time.Duration
	retryDelay     time.Duration
	maxStaleAge    time.Duration
	now            func() time.Time

	mu    sync.Mutex
	cache map[string]cachedForecast
}

func NewWeatherClient() *WeatherClient {
	return &WeatherClient{
		BaseURL:        "https://api.open-meteo.com/v1/forecast",
		HTTPClient:     &http.Client{},
		totalTimeout:   totalTimeout,
		attemptTimeout: attemptTimeout,
		retryDelay:     retryDelay,
		maxStaleAge:    maxStaleAge,
		now:            time.Now,
		cache:          make(map[string]cachedForecast),
	}
}

// GetWeather fetches the forecast from Open-Meteo. If Open-Meteo fails but a
// forecast for the same coordinates was fetched within maxStaleAge, that
// forecast is returned with Stale set instead of an error.
func (w *WeatherClient) GetWeather(ctx context.Context, req WeatherRequest) (*WeatherResponse, error) {
	lat := strconv.FormatFloat(req.Latitude, 'f', 4, 64)
	lon := strconv.FormatFloat(req.Longitude, 'f', 4, 64)
	key := lat + "," + lon
	reqURL := fmt.Sprintf(
		"%s?latitude=%s&longitude=%s&current=temperature_2m,apparent_temperature,is_day,weather_code,relative_humidity_2m&daily=temperature_2m_max,temperature_2m_min&hourly=uv_index,precipitation_probability&timezone=auto&forecast_days=1&wind_speed_unit=mph&temperature_unit=fahrenheit&precipitation_unit=inch",
		w.BaseURL, lat, lon,
	)

	resp, err := w.fetchWithRetry(ctx, reqURL)
	if err == nil {
		w.store(key, *resp)
		return resp, nil
	}

	if cached, ok := w.lookup(key); ok {
		return cached, nil
	}
	return nil, err
}

func (w *WeatherClient) fetchWithRetry(ctx context.Context, reqURL string) (*WeatherResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, w.totalTimeout)
	defer cancel()

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		raw, err := w.fetch(ctx, reqURL)
		if err == nil {
			var parsed *WeatherResponse
			parsed, err = parseResponse(raw)
			if err == nil {
				return parsed, nil
			}
			err = badGateway("%s", err.Error())
		}
		lastErr = err

		var we *Error
		if errors.As(err, &we) && we.upstreamStatus >= 400 && we.upstreamStatus < 500 && we.upstreamStatus != http.StatusTooManyRequests {
			break // our request is wrong; retrying will not help
		}
		if attempt == maxAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return nil, lastErr
		case <-time.After(w.retryDelay * time.Duration(attempt)):
		}
	}
	return nil, lastErr
}

func (w *WeatherClient) fetch(ctx context.Context, reqURL string) (openMeteoResponse, error) {
	var raw openMeteoResponse

	ctx, cancel := context.WithTimeout(ctx, w.attemptTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return raw, &Error{Status: http.StatusInternalServerError, Msg: "failed to build open-meteo request"}
	}

	resp, err := w.HTTPClient.Do(req)
	if err != nil {
		return raw, callError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		e := badGateway("unexpected status from open-meteo: %d", resp.StatusCode)
		e.upstreamStatus = resp.StatusCode
		return raw, e
	}

	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		if isTimeout(err) {
			return raw, timeoutError(err)
		}
		return raw, badGateway("failed to decode response: %v", unwrapURL(err))
	}

	return raw, nil
}

// callError turns a transport error into a short message without the
// request URL (which carries the client's coordinates).
func callError(err error) *Error {
	if isTimeout(err) {
		return timeoutError(err)
	}
	return &Error{
		Status: http.StatusGatewayTimeout,
		Msg:    fmt.Sprintf("failed to call open-meteo: %v", unwrapURL(err)),
	}
}

func timeoutError(err error) *Error {
	msg := "failed to call open-meteo: timeout"
	if errors.Is(err, context.Canceled) {
		msg = "failed to call open-meteo: request canceled"
	}
	return &Error{Status: http.StatusGatewayTimeout, Msg: msg}
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// unwrapURL strips the *url.Error wrapper, whose message includes the URL.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func (w *WeatherClient) store(key string, resp WeatherResponse) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	for k, c := range w.cache {
		if now.Sub(c.fetchedAt) > w.maxStaleAge {
			delete(w.cache, k)
		}
	}
	w.cache[key] = cachedForecast{resp: resp, fetchedAt: now}
}

// lookup returns a copy of the cached forecast for key, marked stale, if it
// is no older than maxStaleAge.
func (w *WeatherClient) lookup(key string) (*WeatherResponse, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c, ok := w.cache[key]
	if !ok {
		return nil, false
	}
	age := w.now().Sub(c.fetchedAt)
	if age > w.maxStaleAge {
		return nil, false
	}
	resp := c.resp
	resp.Stale = true
	resp.AgeSeconds = int64(age / time.Second)
	return &resp, true
}

func parseResponse(raw openMeteoResponse) (*WeatherResponse, error) {
	// Current.Time is ISO 8601 local time ("2026-07-19T21:00"); the hour
	// indexes into the hourly arrays because timezone=auto keeps them local.
	if len(raw.Current.Time) < 13 {
		return nil, fmt.Errorf("unexpected current time from open-meteo: %q", raw.Current.Time)
	}
	currentHour, err := strconv.Atoi(raw.Current.Time[11:13])
	if err != nil || currentHour < 0 || currentHour > 23 {
		return nil, fmt.Errorf("unexpected current time from open-meteo: %q", raw.Current.Time)
	}
	if len(raw.Daily.MinTemp) == 0 || len(raw.Daily.MaxTemp) == 0 {
		return nil, fmt.Errorf("missing daily data from open-meteo")
	}
	if currentHour >= len(raw.Hourly.PrecipProbability) || currentHour >= len(raw.Hourly.UVIndex) {
		return nil, fmt.Errorf("missing hourly data from open-meteo for hour %d", currentHour)
	}

	return &WeatherResponse{
		CurrentTemperature: round(raw.Current.Temperature),
		FeelsLike:          round(raw.Current.ApparentTemperature),
		IsDay:              raw.Current.IsDay,
		WeatherCode:        raw.Current.WeatherCode,
		Humidity:           round(raw.Current.Humidity),
		MinTemp:            round(raw.Daily.MinTemp[0]),
		MaxTemp:            round(raw.Daily.MaxTemp[0]),
		PrecipProbability:  round(raw.Hourly.PrecipProbability[currentHour]),
		UVIndex:            round(raw.Hourly.UVIndex[currentHour]),
		TZOffset:           raw.UtcOffsetSeconds / 3600,
	}, nil
}

// round converts to the nearest integer rather than truncating toward
// zero, so 72.9 displays as 73 and -5.9 as -6.
func round(f float64) int {
	return int(math.Round(f))
}
