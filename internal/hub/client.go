// Package hub talks to huggingface.co.
package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"hfsync/internal/hfcache"
)

const endpoint = "https://huggingface.co"

// Client calls the Hub. The token may be changed while requests are running.
type Client struct {
	http  *http.Client
	mu    sync.RWMutex
	token string
}

func New(token string) *Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 60 * time.Second
	t.MaxIdleConnsPerHost = connections
	// HTTP/2 would squeeze all parallel ranges into one TCP connection.
	t.ForceAttemptHTTP2 = false
	t.TLSClientConfig.NextProtos = []string{"http/1.1"}
	return &Client{http: &http.Client{Transport: t}, token: token}
}

func (c *Client) SetToken(t string) {
	c.mu.Lock()
	c.token = t
	c.mu.Unlock()
}

func (c *Client) request(ctx context.Context, u string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "HFSync/1.0")
	c.mu.RLock()
	defer c.mu.RUnlock()
	// net/http drops this header when redirected to another domain (the CDN).
	if c.token != "" && strings.HasPrefix(u, endpoint+"/") {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

// ErrToken means Hugging Face doesn't accept a token.
var ErrToken = errors.New("Hugging Face doesn't recognize this token. Check that you copied all of it and that it hasn't been revoked.")

// User returns the name of the account the client's token belongs to.
func (c *Client) User(ctx context.Context) (string, error) {
	var who struct{ Name string }
	_, err := c.getJSON(ctx, endpoint+"/api/whoami-v2", &who)
	if e := (*statusError)(nil); errors.As(err, &e) && e.code == http.StatusUnauthorized {
		return "", ErrToken
	}
	return who.Name, err
}

type statusError struct {
	code int
	msg  string
}

func (e *statusError) Error() string { return e.msg }

func checkStatus(res *http.Response) error {
	if res.StatusCode < 300 {
		return nil
	}
	msg := res.Header.Get("X-Error-Message")
	switch res.StatusCode {
	case 401, 403:
		msg = "Hugging Face refused access. The model may be private or gated: accept its terms on huggingface.co and add an access token in Settings."
	case 404:
		msg = "Not found on Hugging Face."
	case 429:
		msg = "Hugging Face is limiting requests. Try again in a few minutes."
	default:
		if msg == "" {
			msg = "Hugging Face returned an error: " + res.Status
		}
	}
	return &statusError{res.StatusCode, msg}
}

func (c *Client) getJSON(ctx context.Context, u string, out any) (http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	req, err := c.request(ctx, u)
	if err != nil {
		return nil, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, offline(err)
	}
	defer res.Body.Close()
	if err := checkStatus(res); err != nil {
		return nil, err
	}
	return res.Header, json.NewDecoder(res.Body).Decode(out)
}

func offline(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("can't reach Hugging Face: %w", ue.Err)
	}
	return err
}

// Model is a search result.
type Model struct {
	ID        string   `json:"id"`
	Downloads int64    `json:"downloads"`
	Likes     int64    `json:"likes"`
	Task      string   `json:"pipeline_tag"`
	Tags      []string `json:"tags"`
	Modified  string   `json:"lastModified"`
	Gated     Gated    `json:"gated"`
	Trending  float64  `json:"trendingScore"`
}

// Gated is false, "auto" or "manual" in the API.
type Gated bool

func (g *Gated) UnmarshalJSON(b []byte) error {
	*g = string(b) != "false" && string(b) != "null"
	return nil
}

func modelsURL(q url.Values) string {
	for _, f := range []string{"downloads", "likes", "pipeline_tag", "tags", "lastModified", "gated", "trendingScore"} {
		q.Add("expand[]", f)
	}
	return endpoint + "/api/models?" + q.Encode()
}

const (
	searchLimit = 40
	maxSearches = 12   // at once, for one search by the user
	wideLimit   = 1000 // the most the Hub returns
)

// Search finds models that have any of the given formats, which are Hub tags
// such as "gguf", and do any of the given tasks, such as "text-to-image". No
// formats or tasks means all of them. The Hub can't search for alternatives, so
// each combination is searched separately and the results are merged. When there
// are too many, many more models are fetched and the tasks are picked out here.
func (c *Client) Search(ctx context.Context, query string, formats, tasks []string, sort string) ([]Model, error) {
	if len(formats) == 0 {
		formats = []string{""}
	}
	limit, each := searchLimit, tasks
	if len(formats)*len(tasks) > maxSearches {
		limit, each = wideLimit, nil
	}
	if len(each) == 0 {
		each = []string{""}
	}
	found := make([][]Model, len(formats)*len(each))
	errs := make([]error, len(found))
	var wg sync.WaitGroup
	for i, f := range formats {
		for j, t := range each {
			n := i*len(each) + j
			wg.Go(func() { found[n], errs[n] = c.search(ctx, query, f, t, sort, limit) })
		}
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	if limit == wideLimit {
		for i := range found {
			found[i] = slices.DeleteFunc(found[i], func(m Model) bool { return !slices.Contains(tasks, m.Task) })
		}
	}
	if len(found) == 1 {
		return found[0][:min(len(found[0]), searchLimit)], nil // in the Hub's own order
	}
	return merge(found, sort), nil
}

// merge combines result lists, each sorted from high to low, without duplicates.
func merge(lists [][]Model, by string) []Model {
	seen := map[string]bool{}
	var out []Model
	for _, l := range lists {
		for _, m := range l {
			if !seen[m.ID] {
				seen[m.ID] = true
				out = append(out, m)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Model) int {
		switch by {
		case "downloads":
			return cmp.Compare(b.Downloads, a.Downloads)
		case "likes":
			return cmp.Compare(b.Likes, a.Likes)
		case "lastModified":
			return cmp.Compare(b.Modified, a.Modified) // ISO dates
		}
		return cmp.Compare(b.Trending, a.Trending)
	})
	return out[:min(len(out), searchLimit)]
}

func (c *Client) search(ctx context.Context, query, format, task, sort string, limit int) ([]Model, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}, "sort": {sort}, "direction": {"-1"}}
	if query != "" {
		q.Set("search", query)
	}
	if format != "" {
		q.Set("filter", format)
	}
	if task != "" {
		q.Set("pipeline_tag", task)
	}
	var out []Model
	_, err := c.getJSON(ctx, modelsURL(q), &out)
	return out, err
}

// Quantized finds other repos holding quantized versions of a model.
func (c *Client) Quantized(ctx context.Context, id string) ([]Model, error) {
	var out []Model
	_, err := c.getJSON(ctx, modelsURL(url.Values{
		"filter": {"base_model:quantized:" + id}, "limit": {"30"}, "sort": {"downloads"}, "direction": {"-1"},
	}), &out)
	return out, err
}

// Info is a model's current revision.
type Info struct {
	Model
	Commit string `json:"sha"`
}

func (c *Client) Info(ctx context.Context, id string) (*Info, error) {
	var out Info
	if _, err := c.getJSON(ctx, endpoint+"/api/models/"+id+"/revision/main", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// Tree lists all files of a revision.
func (c *Client) Tree(ctx context.Context, id, commit string) ([]hfcache.Want, error) {
	u := endpoint + "/api/models/" + id + "/tree/" + commit + "?recursive=true"
	var out []hfcache.Want
	for u != "" {
		var page []struct {
			Type string `json:"type"`
			Path string `json:"path"`
			Size int64  `json:"size"`
			OID  string `json:"oid"`
			Xet  string `json:"xetHash"`
			LFS  *struct {
				OID  string `json:"oid"`
				Size int64  `json:"size"`
			} `json:"lfs"`
		}
		h, err := c.getJSON(ctx, u, &page)
		if err != nil {
			return nil, err
		}
		for _, f := range page {
			if f.Type != "file" {
				continue
			}
			w := hfcache.Want{Path: f.Path, Size: f.Size, ETag: f.OID, Xet: f.Xet}
			if f.LFS != nil {
				w.ETag, w.Size = f.LFS.OID, f.LFS.Size
			}
			out = append(out, w)
		}
		u = ""
		if m := nextLink.FindStringSubmatch(h.Get("Link")); m != nil && strings.HasPrefix(m[1], endpoint+"/") {
			u = m[1]
		}
	}
	return out, nil
}

func fileURL(id, commit, path string) string {
	parts := strings.Split(path, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return endpoint + "/" + id + "/resolve/" + commit + "/" + strings.Join(parts, "/")
}

// openRange requests bytes [from, to) of a file.
func (c *Client) openRange(ctx context.Context, u string, from, to, size int64) (io.ReadCloser, error) {
	req, err := c.request(ctx, u)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	whole := from == 0 && to == size
	if !whole {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(from, 10)+"-"+strconv.FormatInt(to-1, 10))
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, offline(err)
	}
	if err := checkStatus(res); err != nil {
		res.Body.Close()
		return nil, err
	}
	if !whole && res.StatusCode != http.StatusPartialContent {
		res.Body.Close()
		return nil, errors.New("the server ignored a partial request")
	}
	return res.Body, nil
}
