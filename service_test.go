package kiwikv

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"sync"
	"testing"
	"time"
)

// The client against a running service. Skipped unless KIWI_KEY and KIWI_URL
// are set. It writes and deletes keys starting with "sdk-test-".
func service(t *testing.T) (*Client, string) {
	t.Helper()
	if os.Getenv("KIWI_KEY") == "" || os.Getenv("KIWI_URL") == "" {
		t.Skip("set KIWI_KEY and KIWI_URL to run")
	}
	kv, err := New(os.Getenv("KIWI_KEY"), WithBaseURL(os.Getenv("KIWI_URL")))
	must(t, err)
	id := make([]byte, 4)
	rand.Read(id)
	p := "sdk-test-" + hex.EncodeToString(id) + "."
	t.Cleanup(func() {
		for k, err := range kv.Keys(ctx, p) {
			must(t, err)
			must(t, kv.Delete(ctx, k.Key))
		}
	})
	return kv, p
}

func text(t *testing.T, kv *Client, key string) string {
	t.Helper()
	e, err := kv.Get(ctx, key)
	must(t, err)
	return e.String()
}

func TestServiceValues(t *testing.T) {
	kv, p := service(t)
	saved, err := kv.Put(ctx, p+"text", "héllo", nil)
	must(t, err)
	e, err := kv.Get(ctx, p+"text")
	must(t, err)
	same(t, []string{e.String(), e.VersionID}, []string{"héllo", saved.VersionID})
	if time.Since(e.UpdatedAt).Abs() > time.Minute {
		t.Fatal("updated at", e.UpdatedAt)
	}
	_, err = kv.Put(ctx, p+"json", map[string]any{"name": "Budi", "n": []any{1.0, nil, true}}, nil)
	must(t, err)
	e, err = kv.Get(ctx, p+"json")
	must(t, err)
	var v map[string]any
	must(t, e.JSON(&v))
	same(t, v, map[string]any{"name": "Budi", "n": []any{1.0, nil, true}})
	big := make([]byte, 1_000_000)
	rand.Read(big)
	for _, value := range []any{big, bytes.NewReader(big), bytes.NewBuffer(append([]byte{}, big...))} {
		_, err = kv.Put(ctx, p+"big", value, nil)
		must(t, err)
		same(t, text(t, kv, p+"big") == string(big), true)
	}
	_, err = kv.Put(ctx, p+"empty", "", nil)
	must(t, err)
	same(t, text(t, kv, p+"empty"), "")
	odd := p + "user:1 é?#%+& 😀"
	_, err = kv.Put(ctx, odd, "odd", nil)
	must(t, err)
	same(t, text(t, kv, odd), "odd")
	page, err := kv.List(ctx, &ListOptions{Prefix: odd})
	must(t, err)
	same(t, page.Keys[0].Key, odd)
	has, err := kv.Has(ctx, p+"missing")
	must(t, err)
	same(t, has, false)
	must(t, kv.Delete(ctx, p+"missing"))
}

func TestServiceVersions(t *testing.T) {
	kv, p := service(t)
	doc := p + "doc"
	v1, err := kv.Put(ctx, doc, "one", nil)
	must(t, err)
	_, err = kv.Put(ctx, doc, "x", &PutOptions{OnlyIfNew: true})
	same(t, errors.Is(err, ErrConflict), true)
	v2, err := kv.Put(ctx, doc, "two", &PutOptions{IfMatch: v1.VersionID})
	must(t, err)
	_, err = kv.Put(ctx, doc, "stale", &PutOptions{IfMatch: v1.VersionID})
	same(t, errors.Is(err, ErrConflict), true)
	vs, err := kv.Versions(ctx, doc)
	must(t, err)
	same(t, []string{vs[0].VersionID, vs[1].VersionID}, []string{v2.VersionID, v1.VersionID})
	old, err := kv.GetVersion(ctx, doc, v1.VersionID)
	must(t, err)
	same(t, old.String(), "one")
	_, err = kv.Restore(ctx, doc, v1.VersionID)
	must(t, err)
	same(t, text(t, kv, doc), "one")
	must(t, kv.Delete(ctx, doc))
	_, err = kv.Get(ctx, doc)
	same(t, errors.Is(err, ErrNotFound), true)
	_, err = kv.Restore(ctx, doc, v2.VersionID)
	must(t, err)
	same(t, text(t, kv, doc), "two")
	vs, err = kv.Versions(ctx, p+"never")
	must(t, err)
	same(t, len(vs), 0)
}

func TestServiceExpiryAndCounters(t *testing.T) {
	kv, p := service(t)
	tmp, err := kv.Put(ctx, p+"tmp", "t", &PutOptions{ExpiresAt: time.Now().Add(time.Hour)})
	must(t, err)
	if left := time.Until(tmp.ExpiresAt); left < 58*time.Minute || left > time.Hour {
		t.Fatal("expires in", left)
	}
	_, err = kv.Put(ctx, p+"gone", "t", &PutOptions{ExpiresIn: time.Second})
	must(t, err)
	time.Sleep(2 * time.Second)
	has, err := kv.Has(ctx, p+"gone")
	must(t, err)
	same(t, has, false)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				if _, err := kv.Incr(ctx, p+"n", 1, nil); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	n, err := kv.Incr(ctx, p+"n", -2, nil)
	must(t, err)
	same(t, n, int64(38))
}

func TestServiceListingUsageAndRefusals(t *testing.T) {
	kv, p := service(t)
	for _, k := range []string{"a.1", "a.2", "a.3", "b.1"} {
		_, err := kv.Put(ctx, p+k, k, nil)
		must(t, err)
	}
	page, err := kv.List(ctx, &ListOptions{Prefix: p + "a.", Limit: 2})
	must(t, err)
	same(t, len(page.Keys), 2)
	page, err = kv.List(ctx, &ListOptions{Prefix: p + "a.", Limit: 2, Cursor: page.Cursor})
	must(t, err)
	same(t, []string{page.Keys[0].Key, page.Cursor}, []string{p + "a.3", ""})
	u, err := kv.Usage(ctx)
	must(t, err)
	same(t, u.Plan != "" && u.Requests.Used > 0, true)
	bad, err := New("kiwi_nope", WithBaseURL(os.Getenv("KIWI_URL")))
	must(t, err)
	_, err = bad.Get(ctx, "a")
	var e *Error
	same(t, errors.As(err, &e) && e.Status == 401, true)
}
