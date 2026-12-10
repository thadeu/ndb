package catalog

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// ParseDuration reads a positive duration for ttl and retention: Go syntax
// ("90m", "1h30m"), plus "d" (24 h) and "w" (7 d) as a single number.
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)

	if s == "" {
		return 0, errors.New("empty duration")
	}

	d, err := parse(s)
	if err != nil {
		return 0, err
	}

	if d <= 0 {
		return 0, errors.New("duration must be positive: " + s)
	}

	return d, nil
}

func parse(s string) (time.Duration, error) {
	for suffix, unit := range map[string]time.Duration{"d": 24 * time.Hour, "w": 7 * 24 * time.Hour} {
		num, ok := strings.CutSuffix(s, suffix)
		if !ok {
			continue
		}

		n, err := strconv.ParseInt(num, 10, 64)
		if err != nil {
			return 0, errors.New("bad duration: " + s)
		}

		return time.Duration(n) * unit, nil
	}

	return time.ParseDuration(s)
}

// Cutoff is the instant before which data is past s (a ttl or a
// retention), at now. Besides the durations of ParseDuration, a ttl and a
// retention take calendar months: "6mo" is six months before now.
func Cutoff(s string, now time.Time) (time.Time, error) {
	months, d, err := parseLife(s)

	if err != nil {
		return time.Time{}, err
	}

	return now.AddDate(0, -months, 0).Add(-d), nil
}

// Expiry is when data of time at is past s (a ttl): at plus s.
func Expiry(s string, at time.Time) (time.Time, error) {
	months, d, err := parseLife(s)

	if err != nil {
		return time.Time{}, err
	}

	return at.AddDate(0, months, 0).Add(d), nil
}

// parseLife reads a ttl or a retention: months ("6mo") or a duration.
func parseLife(s string) (int, time.Duration, error) {
	if num, ok := strings.CutSuffix(strings.TrimSpace(s), "mo"); ok {
		n, err := strconv.Atoi(num)

		if err != nil || n <= 0 || num != strconv.Itoa(n) {
			return 0, 0, errors.New("bad duration: " + s)
		}

		return n, 0, nil
	}

	d, err := ParseDuration(s)

	return 0, d, err
}

// MaxPITR is the longest PITR window. Older mistakes are a job for backups.
const MaxPITR = 7 * 24 * time.Hour

// ParsePITR reads a PITR window: "off" (0), or a duration up to MaxPITR.
func ParsePITR(s string) (time.Duration, error) {
	if strings.TrimSpace(s) == "off" {
		return 0, nil
	}

	d, err := ParseDuration(s)
	if err != nil {
		return 0, err
	}

	if d > MaxPITR {
		return 0, errors.New("the pitr window is at most 7d: " + s)
	}

	return d, nil
}
