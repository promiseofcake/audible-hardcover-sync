package audible

import (
	"testing"
	"time"
)

func TestParseLastPositions(t *testing.T) {
	raw := []byte(`{"asin_last_position_heard_annots":[
		{"asin":"A","last_position_heard":{"last_updated":"2026-12-23 05:23:01.757","position_ms":1,"status":"Exists"}},
		{"asin":"B","last_position_heard":{"status":"DoesNotExist"}},
		{"asin":"C","last_position_heard":{"last_updated":"garbage","status":"Exists"}},
		{"asin":"D"}
	],"response_groups":["always-returned"]}`)
	got := map[string]time.Time{}
	if err := parseLastPositions(raw, got); err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 23, 5, 23, 1, 757_000_000, time.UTC)
	if len(got) != 1 || !got["A"].Equal(want) {
		t.Errorf("got %v, want only A at %v", got, want)
	}
	if err := parseLastPositions([]byte("nope"), got); err == nil {
		t.Error("bad JSON accepted")
	}
}
