package hardcover

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseRateLimit(t *testing.T) {
	tests := []struct {
		name   string
		header string
		want   []rateLimitEntry
	}{
		{
			name:   "free tier with daily",
			header: `"Free (JWT)";r=4;t=0, "daily";r=4965;t=32269`,
			want: []rateLimitEntry{
				{Name: "Free (JWT)", Remaining: 4, Reset: 0},
				{Name: "daily", Remaining: 4965, Reset: 32269 * time.Second},
			},
		},
		{
			name:   "empty",
			header: "",
			want:   nil,
		},
		{
			name:   "malformed entry skipped",
			header: `garbage, "daily";r=0;t=10`,
			want:   []rateLimitEntry{{Name: "daily", Remaining: 0, Reset: 10 * time.Second}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseRateLimit(tt.header)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d entries %+v, want %d", len(got), got, len(tt.want))
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("entry %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestParseRateLimitPolicy(t *testing.T) {
	got := parseRateLimitPolicy(`"Supporter (JWT)";q=60;w=60;burst=15, "daily";q=50000;w=86400`)
	want := []rateLimitPolicy{
		{Name: "Supporter (JWT)", Quota: 60, Window: 60 * time.Second, Burst: 15},
		{Name: "daily", Quota: 50000, Window: 86400 * time.Second},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func headers(rl, policy string) http.Header {
	h := http.Header{}
	if rl != "" {
		h.Set("RateLimit", rl)
	}
	if policy != "" {
		h.Set("RateLimit-Policy", policy)
	}
	return h
}

const freePolicy = `"Free (JWT)";q=60;w=60;burst=5, "daily";q=5000;w=86400`

func TestLimiter_BurstRemainingAllowsImmediateRequest(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newLimiter(time.Second)
	l.observe(headers(`"Free (JWT)";r=3;t=0, "daily";r=100;t=500`, freePolicy), now)
	if got := l.wait(now); got != 0 {
		t.Fatalf("wait = %v, want 0 while burst remains", got)
	}
}

func TestLimiter_EmptyBurstWaitsForRefill(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newLimiter(time.Second)
	// t=0 with r=0: bucket refills at q/w = 1 req/s, so wait one refill.
	l.observe(headers(`"Free (JWT)";r=0;t=0, "daily";r=100;t=500`, freePolicy), now)
	if got := l.wait(now); got != time.Second {
		t.Fatalf("wait = %v, want 1s refill", got)
	}
}

func TestLimiter_EmptyBurstUsesResetWhenLonger(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newLimiter(time.Second)
	l.observe(headers(`"Free (JWT)";r=0;t=3, "daily";r=100;t=500`, freePolicy), now)
	if got := l.wait(now); got != 3*time.Second {
		t.Fatalf("wait = %v, want 3s", got)
	}
}

func TestLimiter_NoHeadersFallsBackToFixedGap(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newLimiter(1100 * time.Millisecond)
	l.observe(http.Header{}, now)
	if got := l.wait(now.Add(100 * time.Millisecond)); got != time.Second {
		t.Fatalf("wait = %v, want 1s remaining of fallback gap", got)
	}
}

func TestLimiter_DailyExhausted(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newLimiter(time.Second)
	l.observe(headers(`"Free (JWT)";r=4;t=0, "daily";r=0;t=600`, freePolicy), now)
	if err := l.dailyErr(now.Add(time.Minute)); !errors.Is(err, ErrDailyQuotaExhausted) {
		t.Fatalf("dailyErr = %v, want ErrDailyQuotaExhausted", err)
	}
	if err := l.dailyErr(now.Add(11 * time.Minute)); err != nil {
		t.Fatalf("dailyErr after reset = %v, want nil", err)
	}
}

func TestLimiter_ReportsTier(t *testing.T) {
	l := newLimiter(time.Second)
	l.observe(headers("", `"Supporter (JWT)";q=60;w=60;burst=15, "daily";q=50000;w=86400`), time.Unix(0, 0))
	if l.tier != "Supporter (JWT)" {
		t.Fatalf("tier = %q, want Supporter (JWT)", l.tier)
	}
}

func TestClient_DailyExhaustedStopsBeforeRequest(t *testing.T) {
	calls := 0
	_, c := newTestServer(t, func(string, map[string]any) (any, error) {
		calls++
		return map[string]any{}, nil
	})
	c.limiter.observe(headers(`"Free (JWT)";r=4;t=0, "daily";r=0;t=600`, freePolicy), time.Now())
	err := c.do(context.Background(), "query { me { id } }", nil, nil)
	if !errors.Is(err, ErrDailyQuotaExhausted) {
		t.Fatalf("err = %v, want ErrDailyQuotaExhausted", err)
	}
	if calls != 0 {
		t.Fatalf("server called %d times, want 0", calls)
	}
}

func TestLimiter_WaitsForEnoughBucketForTheRequestCost(t *testing.T) {
	l := newLimiter(time.Second)
	now := time.Now()
	l.observe(headers(`"Free (JWT)";r=1;t=0, "daily";r=4000;t=600`, `"Free (JWT)";q=60;w=60;burst=5`), now)
	if w := l.waitFor(now, 1); w != 0 {
		t.Errorf("cost 1 with 1 left: wait %v, want 0", w)
	}
	if w := l.waitFor(now, 2); w != time.Second {
		t.Errorf("cost 2 with 1 left: wait %v, want 1s for one refill", w)
	}
	// A second later the refill covers it.
	if w := l.waitFor(now.Add(time.Second), 2); w != 0 {
		t.Errorf("cost 2 a second later: wait %v, want 0", w)
	}
}

func TestLimiter_RefillIsCappedAtBurst(t *testing.T) {
	l := newLimiter(time.Second)
	now := time.Now()
	l.observe(headers(`"Free (JWT)";r=0;t=0`, `"Free (JWT)";q=60;w=60;burst=5`), now)
	// Long after, the bucket holds at most 5.
	later := now.Add(time.Hour)
	if w := l.waitFor(later, 5); w != 0 {
		t.Errorf("cost 5 after an hour: wait %v, want 0", w)
	}
}

func TestLimiter_ReserveSpacesBackgroundRequests(t *testing.T) {
	l := newLimiter(0)
	now := time.Now()
	if w, _ := l.reserve(now, 1, time.Second); w != 0 {
		t.Fatalf("first reserve waited %v", w)
	}
	if w, _ := l.reserve(now.Add(400*time.Millisecond), 2, time.Second); w != 1600*time.Millisecond {
		t.Errorf("cost-2 reserve 400ms later = %v, want 1.6s", w)
	}
	// Foreground requests (no gap) aren't held back.
	if w, _ := l.reserve(now.Add(400*time.Millisecond), 1, 0); w != 0 {
		t.Errorf("foreground reserve = %v, want 0", w)
	}
}

func TestLimiter_ReserveCountsRequestsAgainstTheBucket(t *testing.T) {
	// Two callers at once with 1 request left: the second waits for a
	// refill instead of both drawing on the same request.
	l := newLimiter(time.Second)
	now := time.Now()
	l.observe(headers(`"Free (JWT)";r=1;t=0`, `"Free (JWT)";q=60;w=60;burst=5`), now)
	if w, _ := l.reserve(now, 1, 0); w != 0 {
		t.Fatalf("first reserve = %v", w)
	}
	if w, _ := l.reserve(now, 1, 0); w <= 0 {
		t.Errorf("second reserve with the bucket spent = %v, want a wait", w)
	}
}

func TestClient_BackgroundContextIsPaced(t *testing.T) {
	old := backgroundGap
	backgroundGap = 60 * time.Millisecond
	t.Cleanup(func() { backgroundGap = old })
	c := New("t")
	c.limiter = newLimiter(0)
	ctx := WithBackground(context.Background())
	start := time.Now()
	for range 3 {
		if err := c.pace(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d < 110*time.Millisecond {
		t.Errorf("3 background requests took %v, want about 120ms", d)
	}
}

func TestLimiter_StaleResponseIsIgnored(t *testing.T) {
	// Request 2's answer arrives first and reports 1 left (less request 1,
	// still in flight: 0); request 1's older answer, reporting 4, must not
	// raise it again.
	l := newLimiter(time.Second)
	now := time.Now()
	policy := `"Free (JWT)";q=60;w=60;burst=5`
	_, s1 := l.reserve(now, 1, 0)
	_, s2 := l.reserve(now, 1, 0)
	l.observeSeq(headers(`"Free (JWT)";r=1;t=0`, policy), now, s2)
	l.done(s2)
	l.observeSeq(headers(`"Free (JWT)";r=4;t=0`, policy), now, s1)
	l.done(s1)
	if l.remaining != 0 {
		t.Errorf("remaining = %d, want 0 from the newer answer", l.remaining)
	}
}

func TestLimiter_InFlightRequestsComeOffTheReportedCount(t *testing.T) {
	// Two requests out; the first answer says 3 left, but the second
	// request is still on its way, so 2 are really left.
	l := newLimiter(time.Second)
	now := time.Now()
	_, s1 := l.reserve(now, 1, 0)
	_, _ = l.reserve(now, 1, 0)
	l.observeSeq(headers(`"Free (JWT)";r=3;t=0`, `"Free (JWT)";q=60;w=60;burst=5`), now, s1)
	if l.remaining != 2 {
		t.Errorf("remaining = %d, want 2", l.remaining)
	}
}

func TestClient_FinalResponseIsObservedOnce(t *testing.T) {
	// The response hook only observes retried responses, so a final 200
	// isn't counted twice.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("RateLimit-Policy", `"Free (JWT)";q=60;w=60;burst=5`)
		w.Header().Set("RateLimit", `"Free (JWT)";r=3;t=0`)
		w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(srv.Close)
	c := New("t")
	c.endpoint = srv.URL
	if err := c.do(context.Background(), "query Q { x }", nil, nil); err != nil {
		t.Fatal(err)
	}
	if c.limiter.remaining != 3 || c.limiter.lastObserved != 1 {
		t.Errorf("remaining = %d, lastObserved = %d; want 3 and 1", c.limiter.remaining, c.limiter.lastObserved)
	}
}
