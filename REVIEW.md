# Review instructions

Failure in this repo means the LED display shows wrong weather, or nothing at all. That's always Important.

- The weather response must keep one shape whether or not a sensor reading replaced the temperature and humidity. Any change to `WeatherResponse` fields is Important.
- When Open-Meteo query params change, check `parseResponse`: it slices `Current.Time[11:13]` and assumes the hourly and daily arrays line up with `forecast_days=1`.
- Every route stays behind `apiKeyMiddleware`.
- This repo is public: no secrets, home coordinates or server internals in code, tests or comments.
- A claim about behavior needs a file and a line as evidence.
- If a bug is part of a pattern, say so, so every case gets fixed.
- Skip lockfiles, generated code, and anything `scripts/check.sh` or CI already checks.
- Style and naming are a Nit. Report five of those at most.
