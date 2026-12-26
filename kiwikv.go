// Package kiwikv is a small client for the kiwikv key-value API, with version
// history, expiring keys, counters and compare-and-swap. It has no
// dependencies.
//
//	kv, err := kiwikv.New(os.Getenv("KIWI_KEY"))
//	_, err = kv.Put(ctx, "greeting", "Hello", nil)
//	entry, err := kv.Get(ctx, "greeting")
//	fmt.Println(entry.String()) // Hello
package kiwikv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// Version of this client.
	Version = "0.1.1"
	// DefaultBaseURL is where the API lives.
	DefaultBaseURL = "https://api.kiwikv.my.id"
)

// Client talks to kiwikv with one API key. Many goroutines can share it.
type Client struct {
	apiKey  string
	baseURL string
	http    *http.Client
}

// Option changes how New and Connect build a client.
type Option func(*Client)

// WithBaseURL uses another address for the API.
func WithBaseURL(u string) Option {
	return func(c *Client) { c.baseURL = strings.TrimRight(u, "/") }
}

// WithHTTPClient uses your own http.Client, for a timeout or a proxy.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) { c.http = h }
}

// defaultHTTP keeps more connections open to the one host than Go's default of 2.
var defaultHTTP = func() *http.Client {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultClient
	}
	t = t.Clone()
	t.MaxIdleConnsPerHost = 32
	return &http.Client{Transport: t}
}()

// New makes a client for an API key from the dashboard (kiwi_…).
func New(apiKey string, opts ...Option) (*Client, error) {
	if apiKey == "" {
		return nil, errors.New("kiwikv: the API key is empty (get one from the dashboard, kiwi_…)")
	}
	return build(apiKey, opts), nil
}

func build(apiKey string, opts []Option) *Client {
	c := &Client{apiKey: apiKey, baseURL: DefaultBaseURL, http: defaultHTTP}
	for _, o := range opts {
		o(c)
	}
	return c
}

// String leaves the API key out of logs.
func (c *Client) String() string { return "kiwikv.Client(" + c.baseURL + ")" }

// Do makes one API call and answers the response as it came, errors included.
// The caller closes its body.
func (c *Client) Do(ctx context.Context, method, path string, body io.Reader, header http.Header) (*http.Response, error) {
	// Without the "/", the path could change the host the key goes to.
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return c.do(ctx, method, path, body, -1, header)
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, size int64, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	if size == 0 {
		req.Body, req.ContentLength = http.NoBody, 0
	} else if size > 0 {
		req.ContentLength = size
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "kiwikv-go/"+Version)
	}
	return c.http.Do(req)
}

// call makes a call, reads the whole answer and turns a refusal into *Error.
func (c *Client) call(ctx context.Context, method, path string, body io.Reader, size int64, header http.Header) (*http.Response, []byte, error) {
	res, err := c.do(ctx, method, path, body, size, header)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, nil, err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, nil, refusal(res, data)
	}
	return res, data, nil
}

func (c *Client) getJSON(ctx context.Context, path string, into any) error {
	_, data, err := c.call(ctx, http.MethodGet, path, nil, -1, nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

// VersionInfo describes one saved version of a key.
type VersionInfo struct {
	// VersionID is for GetVersion, Restore and PutOptions.IfMatch.
	VersionID string
	UpdatedAt time.Time
	// ContentType the value was saved with.
	ContentType string
	// ExpiresAt is zero when the value doesn't expire.
	ExpiresAt time.Time
}

// Entry is a value with its version id, time and expiry.
type Entry struct {
	VersionInfo
	Value []byte
}

// String is the value as text.
func (e *Entry) String() string { return string(e.Value) }

// JSON decodes the value into v, as json.Unmarshal does.
func (e *Entry) JSON(v any) error { return json.Unmarshal(e.Value, v) }

func info(h http.Header) VersionInfo {
	v := VersionInfo{VersionID: h.Get("X-Version-Id"), ContentType: h.Get("Content-Type")}
	if v.VersionID == "" {
		v.VersionID = strings.Trim(strings.TrimPrefix(h.Get("ETag"), "W/"), `"`)
	}
	v.UpdatedAt, _ = time.Parse(time.RFC3339, h.Get("X-Updated-At"))
	if s, err := strconv.ParseInt(h.Get("Kiwi-Expires-At"), 10, 64); err == nil {
		v.ExpiresAt = time.Unix(s, 0)
	}
	return v
}

func keyPath(key string) (string, error) {
	// "." and ".." would be read as folders in the address.
	if key == "" || key == "." || key == ".." || len(key) > 512 || strings.Contains(key, "/") {
		return "", errors.New(`kiwikv: a key must be 1 to 512 bytes, without "/", and not "." or ".."`)
	}
	return "/kv/" + url.PathEscape(key), nil
}

// Get reads the newest value. The error is ErrNotFound when the key doesn't exist.
func (c *Client) Get(ctx context.Context, key string) (*Entry, error) {
	return c.GetVersion(ctx, key, "")
}

// GetVersion reads an older version of a key.
func (c *Client) GetVersion(ctx context.Context, key, versionID string) (*Entry, error) {
	path, err := keyPath(key)
	if err != nil {
		return nil, err
	}
	if versionID != "" {
		path += "?version=" + url.QueryEscape(versionID)
	}
	res, data, err := c.call(ctx, http.MethodGet, path, nil, -1, nil)
	if err != nil {
		return nil, err
	}
	return &Entry{info(res.Header), data}, nil
}

// Has says whether the key exists, without downloading it.
func (c *Client) Has(ctx context.Context, key string) (bool, error) {
	path, err := keyPath(key)
	if err != nil {
		return false, err
	}
	_, _, err = c.call(ctx, http.MethodHead, path, nil, -1, nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// PutOptions are the choices for Put. The zero value (or nil) is a plain save.
type PutOptions struct {
	// IfMatch saves only if this version is still the newest (compare-and-swap).
	IfMatch string
	// OnlyIfNew saves only if the key doesn't exist yet.
	OnlyIfNew bool
	// ExpiresIn is how long until the value expires, in whole seconds.
	ExpiresIn time.Duration
	// ExpiresAt is when the value expires. Use one of the two.
	ExpiresAt time.Time
	// MaxVersions is how many versions this key keeps, from 1 to your plan's
	// ceiling. 0 leaves it as it is; DefaultVersions puts it back.
	MaxVersions int
	// ContentType replaces the one Put picks from the value.
	ContentType string
}

// DefaultVersions, as PutOptions.MaxVersions, goes back to the plan's own number.
const DefaultVersions = -1

func conditions(ifMatch string, in time.Duration, at time.Time) http.Header {
	h := http.Header{}
	if ifMatch != "" {
		h.Set("If-Match", ifMatch)
	}
	if in != 0 {
		// Part of a second counts as a whole one, so a short wait isn't sent as 0.
		h.Set("Kiwi-Expires-In", strconv.FormatInt(int64((in+time.Second-1)/time.Second), 10))
	}
	if !at.IsZero() {
		h.Set("Kiwi-Expires-At", strconv.FormatInt(at.Unix(), 10))
	}
	return h
}

// Put saves a new version. A string is saved as text, []byte and an io.Reader
// as binary, and anything else as JSON. Put doesn't close a reader.
//
// A reader that can seek, such as a file, is sent as it is read. Any other is
// read into memory first, because the API needs to know a big value's size.
func (c *Client) Put(ctx context.Context, key string, value any, opts *PutOptions) (VersionInfo, error) {
	path, err := keyPath(key)
	if err != nil {
		return VersionInfo{}, err
	}
	body, size, contentType, err := encode(value)
	if err != nil {
		return VersionInfo{}, err
	}
	if opts == nil {
		opts = &PutOptions{}
	}
	h := conditions(opts.IfMatch, opts.ExpiresIn, opts.ExpiresAt)
	if opts.OnlyIfNew {
		h.Set("If-None-Match", "*")
	}
	if opts.MaxVersions == DefaultVersions {
		h.Set("Kiwi-Max-Versions", "default")
	} else if opts.MaxVersions != 0 {
		h.Set("Kiwi-Max-Versions", strconv.Itoa(opts.MaxVersions))
	}
	if opts.ContentType != "" {
		contentType = opts.ContentType
	}
	h.Set("Content-Type", contentType)
	res, _, err := c.call(ctx, http.MethodPut, path, body, size, h)
	if err != nil {
		return VersionInfo{}, err
	}
	return info(res.Header), nil
}

func encode(value any) (body io.Reader, size int64, contentType string, err error) {
	const binary = "application/octet-stream"
	switch v := value.(type) {
	case string:
		return strings.NewReader(v), int64(len(v)), "text/plain; charset=utf-8", nil
	case []byte:
		return bytes.NewReader(v), int64(len(v)), binary, nil
	case io.Reader:
		if s, ok := v.(io.Seeker); ok {
			at, e1 := s.Seek(0, io.SeekCurrent)
			end, e2 := s.Seek(0, io.SeekEnd)
			if e1 == nil && e2 == nil {
				if _, err := s.Seek(at, io.SeekStart); err != nil {
					return nil, 0, "", err
				}
				return io.NopCloser(v), max(0, end-at), binary, nil
			}
		}
		data, err := io.ReadAll(v)
		return bytes.NewReader(data), int64(len(data)), binary, err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, 0, "", err
	}
	data := bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	return bytes.NewReader(data), int64(len(data)), "application/json", nil
}

// Delete deletes the key; a key that doesn't exist is fine. Its versions stay
// for 30 days and can be read or restored.
func (c *Client) Delete(ctx context.Context, key string) error {
	path, err := keyPath(key)
	if err != nil {
		return err
	}
	_, _, err = c.call(ctx, http.MethodDelete, path, nil, -1, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// IncrOptions are the choices for Incr. The zero value (or nil) is a plain add.
type IncrOptions struct {
	IfMatch   string
	ExpiresIn time.Duration
	ExpiresAt time.Time
}

// Incr adds by (which may be negative) to a counter and answers the new total.
func (c *Client) Incr(ctx context.Context, key string, by int64, opts *IncrOptions) (int64, error) {
	path, err := keyPath(key)
	if err != nil {
		return 0, err
	}
	if opts == nil {
		opts = &IncrOptions{}
	}
	h := conditions(opts.IfMatch, opts.ExpiresIn, opts.ExpiresAt)
	h.Set("Content-Type", "text/plain; charset=utf-8")
	amount := strconv.FormatInt(by, 10)
	_, data, err := c.call(ctx, http.MethodPost, path+"/incr", strings.NewReader(amount), int64(len(amount)), h)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
}

// KeyVersion is one line of a key's history.
type KeyVersion struct {
	VersionID      string
	LastModified   time.Time
	IsDeleteMarker bool
	Size           int64
}

// Versions lists the key's versions, newest first, deletes included.
func (c *Client) Versions(ctx context.Context, key string) ([]KeyVersion, error) {
	path, err := keyPath(key)
	if err != nil {
		return nil, err
	}
	var list []KeyVersion
	if err := c.getJSON(ctx, path+"/versions", &list); err != nil {
		return nil, err
	}
	return list, nil
}

// Restore puts an older version back as the newest. It works on a deleted key too.
func (c *Client) Restore(ctx context.Context, key, versionID string) (VersionInfo, error) {
	old, err := c.GetVersion(ctx, key, versionID)
	if err != nil {
		return VersionInfo{}, err
	}
	versions, err := c.Versions(ctx, key)
	if err != nil {
		return VersionInfo{}, err
	}
	opts := &PutOptions{ContentType: old.ContentType}
	if len(versions) > 0 && !versions[0].IsDeleteMarker {
		opts.IfMatch = versions[0].VersionID
	} else {
		opts.OnlyIfNew = true
	}
	return c.Put(ctx, key, old.Value, opts)
}

// KeyListing is one key in a list.
type KeyListing struct {
	Key          string
	Size         int64
	LastModified time.Time
	VersionID    string
}

// ListOptions are the choices for List. The zero value (or nil) lists from the start.
type ListOptions struct {
	Prefix string
	// Limit is keys per page, 1 to 1000. 0 is the API's default, 1000.
	Limit int
	// Cursor comes from the page before.
	Cursor string
}

// ListPage is one page of keys.
type ListPage struct {
	Keys []KeyListing
	// Cursor is for the next page; empty on the last one.
	Cursor string
}

// List answers one page of live keys, sorted.
func (c *Client) List(ctx context.Context, opts *ListOptions) (*ListPage, error) {
	q := url.Values{}
	if opts != nil {
		if opts.Prefix != "" {
			q.Set("prefix", opts.Prefix)
		}
		if opts.Limit != 0 {
			q.Set("limit", strconv.Itoa(opts.Limit))
		}
		if opts.Cursor != "" {
			q.Set("cursor", opts.Cursor)
		}
	}
	path := "/kv"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var page ListPage
	if err := c.getJSON(ctx, path, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// Keys goes through every live key with a prefix ("" for all), page after
// page. It stops after the first error.
//
//	for k, err := range kv.Keys(ctx, "user:") { … }
func (c *Client) Keys(ctx context.Context, prefix string) iter.Seq2[KeyListing, error] {
	return func(yield func(KeyListing, error) bool) {
		opts := ListOptions{Prefix: prefix}
		for {
			page, err := c.List(ctx, &opts)
			if err != nil {
				yield(KeyListing{}, err)
				return
			}
			for _, k := range page.Keys {
				if !yield(k, nil) {
					return
				}
			}
			if page.Cursor == "" {
				return
			}
			opts.Cursor = page.Cursor
		}
	}
}

// Amount is something the plan counts.
type Amount struct {
	Used int64
	// Included is nil when the plan has no limit on it.
	Included *int64
}

// UnmarshalJSON reads "unlimited" as no limit.
func (a *Amount) UnmarshalJSON(data []byte) error {
	var raw struct {
		Used     float64
		Included any
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*a = Amount{Used: int64(raw.Used)}
	if n, ok := raw.Included.(float64); ok {
		included := int64(n)
		a.Included = &included
	}
	return nil
}

// Usage is the plan and this month's use of it. A key limited to a prefix gets
// the plan only, and the amounts are nil.
type Usage struct {
	Plan      string
	Month     string
	Storage   *Amount
	Requests  *Amount
	Downloads *Amount
	// Raw is the whole answer, which has more.
	Raw json.RawMessage `json:"-"`
}

// Usage answers your plan and this month's usage against it.
func (c *Client) Usage(ctx context.Context) (*Usage, error) {
	var raw json.RawMessage
	if err := c.getJSON(ctx, "/usage", &raw); err != nil {
		return nil, err
	}
	u := &Usage{Raw: raw}
	if err := json.Unmarshal(raw, u); err != nil {
		return nil, err
	}
	return u, nil
}
