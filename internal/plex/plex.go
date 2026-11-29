package plex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Section represents a Plex library section.
type Section struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Type  string `json:"type"`
}

// Client communicates with a Plex Media Server instance.
type Client struct {
	HTTP *http.Client
}

// NewClient creates a Plex API client.
func NewClient() *Client {
	return &Client{
		HTTP: &http.Client{Timeout: 30 * time.Second},
	}
}

// RefreshLibrary triggers a Plex library scan for the given section ID (or all sections if empty).
func (c *Client) RefreshLibrary(ctx context.Context, plexURL, token, sectionID string) error {
	plexURL = strings.TrimRight(strings.TrimSpace(plexURL), "/")
	token = strings.TrimSpace(token)
	if plexURL == "" || token == "" {
		return nil
	}

	sectionID = strings.TrimSpace(sectionID)
	if sectionID == "" {
		sectionID = "all"
	}
	endpoint := fmt.Sprintf("%s/library/sections/%s/refresh", plexURL, sectionID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Plex-Token", token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("plex refresh request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("plex refresh returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// ListSections fetches all library sections from Plex so the parent can select their Kids library.
func (c *Client) ListSections(ctx context.Context, plexURL, token string) ([]Section, error) {
	plexURL = strings.TrimRight(strings.TrimSpace(plexURL), "/")
	token = strings.TrimSpace(token)
	if plexURL == "" || token == "" {
		return nil, fmt.Errorf("plex URL and token are required")
	}

	endpoint := fmt.Sprintf("%s/library/sections", plexURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Plex-Token", token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("plex list sections: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("plex returned HTTP %d", resp.StatusCode)
	}

	var payload struct {
		MediaContainer struct {
			Directory []Section `json:"Directory"`
		} `json:"MediaContainer"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode plex sections: %w", err)
	}
	return payload.MediaContainer.Directory, nil
}

// ParseLabels splits a comma-separated label string into trimmed, non-empty label names.
func ParseLabels(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type metadataItem struct {
	RatingKey string `json:"ratingKey"`
	Type      string `json:"type"`
	Label     []struct {
		Tag string `json:"tag"`
	} `json:"Label"`
}

// ApplyLabelsToSection ensures every item in the given Plex library section has all specified labels
// applied and locked (e.g. "Kids" for Plex Home managed profile label restrictions).
// Label matching is case-sensitive to match Plex's case-sensitive sharing restrictions.
// Returns the number of items updated.
func (c *Client) ApplyLabelsToSection(ctx context.Context, plexURL, token, sectionID string, labels []string) (int, error) {
	plexURL = strings.TrimRight(strings.TrimSpace(plexURL), "/")
	token = strings.TrimSpace(token)
	sectionID = strings.TrimSpace(sectionID)
	if plexURL == "" || token == "" || sectionID == "" || len(labels) == 0 {
		return 0, nil
	}

	items, err := c.fetchMetadataList(ctx, fmt.Sprintf("%s/library/sections/%s/all", plexURL, sectionID), token)
	if err != nil {
		return 0, fmt.Errorf("plex list section items: %w", err)
	}
	if len(items) == 0 {
		return 0, nil
	}

	// Plex's /library/sections/{id}/all summary endpoint often omits Label tags.
	// Fetch full item metadata in batches via /library/metadata/{keys} so we see
	// existing labels accurately and preserve them when writing indexed label[i].tag.tag params.
	labelsByKey := c.fetchExistingLabels(ctx, plexURL, token, items)

	updated := 0
	for _, item := range items {
		existingList := labelsByKey[item.RatingKey]
		existing := make(map[string]bool, len(existingList))
		for _, tag := range existingList {
			existing[tag] = true
		}

		var missing []string
		for _, want := range labels {
			if !existing[want] {
				missing = append(missing, want)
			}
		}
		if len(missing) == 0 {
			continue
		}

		allLabels := make([]string, 0, len(existingList)+len(missing))
		allLabels = append(allLabels, existingList...)
		allLabels = append(allLabels, missing...)

		q := url.Values{}
		q.Set("type", plexTypeID(item.Type))
		q.Set("id", item.RatingKey)
		q.Set("label.locked", "1")
		for i, lbl := range allLabels {
			q.Set(fmt.Sprintf("label[%d].tag.tag", i), lbl)
		}

		putURL := fmt.Sprintf("%s/library/sections/%s/all?%s", plexURL, sectionID, q.Encode())
		putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, nil)
		if err != nil {
			return updated, err
		}
		putReq.Header.Set("X-Plex-Token", token)
		putReq.Header.Set("Accept", "application/json")

		putResp, err := c.HTTP.Do(putReq)
		if err != nil {
			return updated, fmt.Errorf("plex label item %s: %w", item.RatingKey, err)
		}
		putResp.Body.Close()
		if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
			return updated, fmt.Errorf("plex label item %s returned HTTP %d", item.RatingKey, putResp.StatusCode)
		}
		updated++
	}
	return updated, nil
}

func (c *Client) fetchMetadataList(ctx context.Context, endpoint, token string) ([]metadataItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Plex-Token", token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("returned HTTP %d", resp.StatusCode)
	}

	var payload struct {
		MediaContainer struct {
			Metadata []metadataItem `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode metadata: %w", err)
	}
	return payload.MediaContainer.Metadata, nil
}

func (c *Client) fetchExistingLabels(ctx context.Context, plexURL, token string, items []metadataItem) map[string][]string {
	out := make(map[string][]string, len(items))
	for _, it := range items {
		out[it.RatingKey] = extractLabels(it)
	}

	const batchSize = 50
	for start := 0; start < len(items); start += batchSize {
		end := start + batchSize
		if end > len(items) {
			end = len(items)
		}
		keys := make([]string, 0, end-start)
		for _, it := range items[start:end] {
			if it.RatingKey != "" {
				keys = append(keys, it.RatingKey)
			}
		}
		if len(keys) == 0 {
			continue
		}
		detailURL := fmt.Sprintf("%s/library/metadata/%s", plexURL, strings.Join(keys, ","))
		detailed, err := c.fetchMetadataList(ctx, detailURL, token)
		if err != nil {
			// Fall back to labels from the section listing if batch metadata lookup fails.
			continue
		}
		for _, d := range detailed {
			out[d.RatingKey] = extractLabels(d)
		}
	}
	return out
}

func extractLabels(item metadataItem) []string {
	if len(item.Label) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(item.Label))
	out := make([]string, 0, len(item.Label))
	for _, l := range item.Label {
		tag := strings.TrimSpace(l.Tag)
		if tag != "" && !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	return out
}

func plexTypeID(t string) string {
	switch strings.ToLower(t) {
	case "show":
		return "2"
	case "season":
		return "3"
	case "episode":
		return "4"
	default:
		// Plex "Other Videos" items use type "movie" (1).
		return "1"
	}
}
