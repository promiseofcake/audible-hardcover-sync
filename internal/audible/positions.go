package audible

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// lastPositionsBatch is how many ASINs go in one last-positions request.
// The endpoint's own cap is unknown; 5 were checked live, and a few dozen
// keep the URL short.
const lastPositionsBatch = 25

// LastListened returns when each book was last listened to, from Audible's
// batch last-positions endpoint, for the asins that have a record. Books
// with no record (status other than "Exists", or no timestamp) are left
// out. It makes only read-only GETs, one per lastPositionsBatch ASINs.
func (c *Client) LastListened(ctx context.Context, asins []string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for start := 0; start < len(asins); start += lastPositionsBatch {
		end := min(start+lastPositionsBatch, len(asins))
		raw, err := c.sdk.GetLastPositionsRaw(ctx, asins[start:end])
		if err != nil {
			return out, fmt.Errorf("audible last positions: %w", err)
		}
		if err := parseLastPositions(raw, out); err != nil {
			return out, err
		}
	}
	return out, nil
}

func parseLastPositions(raw []byte, out map[string]time.Time) error {
	var resp struct {
		Annots []struct {
			ASIN string `json:"asin"`
			LPH  *struct {
				Status      string `json:"status"`
				LastUpdated string `json:"last_updated"`
			} `json:"last_position_heard"`
		} `json:"asin_last_position_heard_annots"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode audible last positions: %w", err)
	}
	for _, a := range resp.Annots {
		if a.LPH == nil || (a.LPH.Status != "" && a.LPH.Status != "Exists") {
			continue
		}
		if t := parseLastUpdated(a.LPH.LastUpdated); t != nil {
			out[a.ASIN] = *t
		}
	}
	return nil
}

// parseLastUpdated accepts RFC 3339 and Audible's zone-less form
// ("2026-12-23 05:23:01.757"), which it reads as UTC: checked live against
// finish times that are marked UTC.
func parseLastUpdated(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if t := parseAudibleTimestamp(s); t != nil {
		return t
	}
	for _, layout := range []string{"2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return &t
		}
	}
	return nil
}
