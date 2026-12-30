package hardcover

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	gosync "sync"
	"time"
)

// ErrDailyQuotaExhausted is returned when Hardcover reports the token's
// daily request quota is used up. Every further request would 429, so
// callers should stop the run rather than fail each remaining book.
var ErrDailyQuotaExhausted = errors.New("hardcover daily request quota exhausted")

const dailyEntryName = "daily"

// rateLimitEntry is one item of Hardcover's RateLimit header, e.g.
// `"Free (JWT)";r=4;t=0` — r requests remaining, resetting in t seconds.
type rateLimitEntry struct {
	Name      string
	Remaining int
	Reset     time.Duration
}

// rateLimitPolicy is one item of the RateLimit-Policy header, e.g.
// `"Free (JWT)";q=60;w=60;burst=5` — q requests per w-second window.
type rateLimitPolicy struct {
	Name   string
	Quota  int
	Window time.Duration
	Burst  int
}

// parseParams splits `"name";k=v;k=v` into the unquoted name and params.
// ok is false when the item has no quoted name.
func parseParams(item string) (name string, params map[string]int, ok bool) {
	parts := strings.Split(strings.TrimSpace(item), ";")
	name = strings.TrimSpace(parts[0])
	if len(name) < 2 || name[0] != '"' || name[len(name)-1] != '"' {
		return "", nil, false
	}
	params = make(map[string]int, len(parts)-1)
	for _, p := range parts[1:] {
		k, v, found := strings.Cut(strings.TrimSpace(p), "=")
		if !found {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			continue
		}
		params[k] = n
	}
	return name[1 : len(name)-1], params, true
}

func parseRateLimit(header string) []rateLimitEntry {
	var out []rateLimitEntry
	for _, item := range strings.Split(header, ",") {
		name, p, ok := parseParams(item)
		if !ok {
			continue
		}
		r, hasR := p["r"]
		if !hasR {
			continue
		}
		out = append(out, rateLimitEntry{Name: name, Remaining: r, Reset: time.Duration(p["t"]) * time.Second})
	}
	return out
}

func parseRateLimitPolicy(header string) []rateLimitPolicy {
	var out []rateLimitPolicy
	for _, item := range strings.Split(header, ",") {
		name, p, ok := parseParams(item)
		if !ok {
			continue
		}
		out = append(out, rateLimitPolicy{
			Name:   name,
			Quota:  p["q"],
			Window: time.Duration(p["w"]) * time.Second,
			Burst:  p["burst"],
		})
	}
	return out
}

// limiter paces requests using what Hardcover reports in its RateLimit
// and RateLimit-Policy response headers, so a Supporter token's larger
// burst and daily quota are used automatically. When a response carries
// no headers, it falls back to a fixed gap between requests.
type limiter struct {
	// mu guards everything below: the sync, web UI searches and an import
	// share one client.
	mu          gosync.Mutex
	fallbackGap time.Duration
	lastSent    time.Time

	// seq numbers reservations; inflight holds the cost of each request
	// sent and not yet answered, and lastObserved the newest answered.
	seq          int64
	inflight     map[int64]int
	lastObserved int64

	nextAllowed    time.Time
	dailyResetAt   time.Time // non-zero while the daily quota is exhausted
	tier           string
	refillInterval time.Duration // window/quota of the tier policy
	burst          int           // bucket size of the tier policy, 0 when unknown

	// remaining is the tier bucket's count at observedAt, when known.
	haveRemaining bool
	remaining     int
	observedAt    time.Time
}

func newLimiter(fallbackGap time.Duration) *limiter {
	return &limiter{fallbackGap: fallbackGap}
}

// observe updates pacing from a response's headers, received at now.
func (l *limiter) observe(h http.Header, now time.Time) {
	l.observeSeq(h, now, 0)
}

// observeSeq is observe for the response to request seq (from reserve; 0
// when unknown). A response to a request older than one already observed
// is stale and ignored, and requests still in flight are taken off the
// reported count, since the server hadn't seen them yet.
func (l *limiter) observeSeq(h http.Header, now time.Time, seq int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if seq != 0 {
		if seq < l.lastObserved {
			return
		}
		l.lastObserved = seq
	}
	defer func() {
		if !l.haveRemaining {
			return
		}
		for s, cost := range l.inflight {
			if s != seq {
				l.remaining -= cost
			}
		}
	}()
	for _, p := range parseRateLimitPolicy(h.Get("RateLimit-Policy")) {
		if p.Name == dailyEntryName {
			continue
		}
		if p.Quota > 0 && p.Window > 0 {
			l.refillInterval = p.Window / time.Duration(p.Quota)
		}
		if p.Burst > 0 {
			l.burst = p.Burst
		}
		if p.Name != l.tier {
			slog.Info("hardcover rate limit tier", "tier", p.Name, "per_window", p.Quota, "window", p.Window, "burst", p.Burst)
			l.tier = p.Name
		}
	}

	entries := parseRateLimit(h.Get("RateLimit"))
	if len(entries) == 0 {
		l.nextAllowed = now.Add(l.fallbackGap)
		return
	}

	l.nextAllowed = now
	for _, e := range entries {
		if e.Name == dailyEntryName {
			if e.Remaining <= 0 {
				l.dailyResetAt = now.Add(e.Reset)
			} else {
				l.dailyResetAt = time.Time{}
			}
			continue
		}
		l.haveRemaining, l.remaining, l.observedAt = true, e.Remaining, now
		if e.Remaining > 0 {
			continue
		}
		// Burst bucket empty: wait for it to reset, and at least one
		// refill interval since t=0 just means "refilling now".
		wait := max(e.Reset, l.refillInterval, l.fallbackGapIfNoPolicy())
		l.nextAllowed = now.Add(wait)
	}
}

// fallbackGapIfNoPolicy covers an empty bucket reported without a policy
// header, where the refill rate is unknown.
func (l *limiter) fallbackGapIfNoPolicy() time.Duration {
	if l.refillInterval > 0 {
		return 0
	}
	return l.fallbackGap
}

// wait returns how long to sleep at now before the next request.
func (l *limiter) wait(now time.Time) time.Duration {
	return l.waitFor(now, 1)
}

// waitFor returns how long to sleep at now before a request that costs
// cost requests. Beyond waiting out an empty bucket, it waits until the
// bucket, refilling one request per refill interval since it was last
// reported, holds enough for the whole request: a query with two
// top-level fields sent with one request left gets a 429.
func (l *limiter) waitFor(now time.Time, cost int) time.Duration {
	w := max(l.nextAllowed.Sub(now), 0)
	if !l.haveRemaining || l.refillInterval <= 0 || cost < 1 {
		return w
	}
	refilled := int(now.Sub(l.observedAt) / l.refillInterval)
	avail := l.remaining + max(refilled, 0)
	if l.burst > 0 {
		avail = min(avail, l.burst)
	}
	if avail >= cost {
		return w
	}
	ready := l.observedAt.Add(time.Duration(cost-l.remaining) * l.refillInterval)
	return max(w, ready.Sub(now))
}

// dailyErr returns ErrDailyQuotaExhausted while the daily quota is used up.
func (l *limiter) dailyErr(now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dailyResetAt.IsZero() || !now.Before(l.dailyResetAt) {
		return nil
	}
	return fmt.Errorf("%w (resets in %s)", ErrDailyQuotaExhausted, l.dailyResetAt.Sub(now).Round(time.Second))
}

// reserve claims a slot for a request costing cost at now, waiting at
// least minGap per unit of cost since the last request when minGap is set.
// It returns 0 when the request may go now, having counted it against the
// bucket so a concurrent caller sees it, or how long to wait otherwise.
func (l *limiter) reserve(now time.Time, cost int, minGap time.Duration) (wait time.Duration, seq int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.waitFor(now, cost)
	if minGap > 0 && !l.lastSent.IsZero() {
		w = max(w, l.lastSent.Add(time.Duration(cost)*minGap).Sub(now))
	}
	if w > 0 {
		return w, 0
	}
	l.lastSent = now
	if l.haveRemaining {
		l.remaining -= cost
	}
	l.seq++
	if l.inflight == nil {
		l.inflight = map[int64]int{}
	}
	l.inflight[l.seq] = cost
	return 0, l.seq
}

// done marks request seq answered (or abandoned).
func (l *limiter) done(seq int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.inflight, seq)
}
