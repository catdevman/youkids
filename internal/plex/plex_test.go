package plex

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseLabels(t *testing.T) {
	got := ParseLabels(" Kids , , YouTube , ")
	if len(got) != 2 || got[0] != "Kids" || got[1] != "YouTube" {
		t.Fatalf("unexpected labels: %#v", got)
	}
}

func TestApplyLabelsToSection(t *testing.T) {
	type putCall struct {
		id     string
		labels []string
	}
	var calls []putCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/library/sections/4/all" {
			w.Header().Set("Content-Type", "application/json")
			// Simulate Plex omitting Label tags in /library/sections/{id}/all summary.
			_, _ = w.Write([]byte(`{
				"MediaContainer": {
					"Metadata": [
						{"ratingKey": "101", "type": "movie"},
						{"ratingKey": "102", "type": "movie"},
						{"ratingKey": "103", "type": "movie"},
						{"ratingKey": "104", "type": "movie"}
					]
				}
			}`))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/library/metadata/101,102,103,104" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"MediaContainer": {
					"Metadata": [
						{"ratingKey": "101", "type": "movie", "Label": [{"tag": "Kids"}]},
						{"ratingKey": "102", "type": "movie", "Label": []},
						{"ratingKey": "103", "type": "movie", "Label": [{"tag": "Family"}]},
						{"ratingKey": "104", "type": "movie", "Label": [{"tag": "kids"}]}
					]
				}
			}`))
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/library/sections/4/all" {
			q := r.URL.Query()
			if q.Get("type") != "1" || q.Get("label.locked") != "1" {
				t.Errorf("unexpected PUT query: %s", r.URL.RawQuery)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if q.Get("label[].tag.tag") != "" {
				t.Errorf("must use indexed label[i].tag.tag, not label[].tag.tag: %s", r.URL.RawQuery)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var gotLabels []string
			for i := 0; ; i++ {
				v := q.Get(fmt.Sprintf("label[%d].tag.tag", i))
				if v == "" {
					break
				}
				gotLabels = append(gotLabels, v)
			}
			calls = append(calls, putCall{id: q.Get("id"), labels: gotLabels})
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := NewClient()
	updated, err := c.ApplyLabelsToSection(context.Background(), srv.URL, "tok", "4", []string{"Kids"})
	if err != nil {
		t.Fatalf("ApplyLabelsToSection: %v", err)
	}
	// 101 already has exact "Kids" -> skipped
	// 102 has none -> gets ["Kids"]
	// 103 has "Family" -> preserves "Family" and adds "Kids" -> ["Family", "Kids"]
	// 104 has lowercase "kids" -> case-sensitive mismatch, adds "Kids" -> ["kids", "Kids"]
	if updated != 3 || len(calls) != 3 {
		t.Fatalf("expected 3 updated items (102, 103, 104), got updated=%d calls=%+v", updated, calls)
	}
	if calls[0].id != "102" || len(calls[0].labels) != 1 || calls[0].labels[0] != "Kids" {
		t.Fatalf("unexpected call[0]: %+v", calls[0])
	}
	if calls[1].id != "103" || len(calls[1].labels) != 2 || calls[1].labels[0] != "Family" || calls[1].labels[1] != "Kids" {
		t.Fatalf("unexpected call[1]: %+v", calls[1])
	}
	if calls[2].id != "104" || len(calls[2].labels) != 2 || calls[2].labels[0] != "kids" || calls[2].labels[1] != "Kids" {
		t.Fatalf("unexpected call[2]: %+v", calls[2])
	}
}
