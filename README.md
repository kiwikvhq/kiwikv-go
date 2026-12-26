# kiwikv for Go

A small client for [kiwikv](https://kiwikv.my.id), a key-value store with version history: every save is kept as a version you can read or restore, with expiring keys, counters and compare-and-swap.

No dependencies. Go 1.23 or newer.

```sh
go get github.com/kiwikvhq/kiwikv-go
```

The package name is `kiwikv`.

```go
import kiwikv "github.com/kiwikvhq/kiwikv-go"

kv, err := kiwikv.New(os.Getenv("KIWI_KEY")) // a key from https://kiwikv.my.id/dashboard

_, err = kv.Put(ctx, "greeting", "Hello", nil)
entry, err := kv.Get(ctx, "greeting")
entry.String() // "Hello"

_, err = kv.Put(ctx, "user:1", User{Name: "Budi"}, nil) // structs and maps are stored as JSON
entry, err = kv.Get(ctx, "user:1")
err = entry.JSON(&user)
```

## Saving

```go
v, err := kv.Put(ctx, "doc", "first draft", nil) // VersionID, UpdatedAt, ContentType, ExpiresAt
kv.Put(ctx, "doc", "second", &kiwikv.PutOptions{IfMatch: v.VersionID}) // only if nobody saved since (compare-and-swap)
kv.Put(ctx, "lock", "me", &kiwikv.PutOptions{OnlyIfNew: true})         // only if the key doesn't exist
kv.Put(ctx, "session", "abc", &kiwikv.PutOptions{ExpiresIn: time.Hour}) // gone in an hour
kv.Put(ctx, "photo", file, &kiwikv.PutOptions{ContentType: "image/png"})
```

A `string` is saved as text, `[]byte` and an `io.Reader` as binary, and anything else as JSON.

## Reading

```go
entry, err := kv.Get(ctx, "doc") // err is ErrNotFound if there's no such key
entry.Value    // the bytes
entry.String() // as text
entry.JSON(&v) // decoded
entry.VersionID, entry.UpdatedAt, entry.ContentType, entry.ExpiresAt

ok, err := kv.Has(ctx, "doc") // without downloading
```

## Versions

```go
versions, err := kv.Versions(ctx, "doc") // newest first, deletes included
old, err := kv.GetVersion(ctx, "doc", versions[1].VersionID)
_, err = kv.Restore(ctx, "doc", versions[1].VersionID) // puts it back as the newest
err = kv.Delete(ctx, "doc") // versions stay for 30 days, so Restore still works
```

## Counters

```go
n, err := kv.Incr(ctx, "page.views", 1, nil)  // 1
n, err = kv.Incr(ctx, "page.views", 10, nil) // 11
n, err = kv.Incr(ctx, "stock", -1, nil)
```

Concurrent calls never lose a count.

## Listing

```go
page, err := kv.List(ctx, &kiwikv.ListOptions{Prefix: "user:", Limit: 100}) // Keys, Cursor
more, err := kv.List(ctx, &kiwikv.ListOptions{Prefix: "user:", Cursor: page.Cursor})

for k, err := range kv.Keys(ctx, "user:") {
	if err != nil {
		return err
	}
	fmt.Println(k.Key, k.Size)
}
```

## Usage

```go
usage, err := kv.Usage(ctx) // your plan and this month's requests, downloads and storage
```

## Errors

Refusals are a `*kiwikv.Error` with the `Status` and the reason:

```go
_, err := kv.Put(ctx, "doc", "x", &kiwikv.PutOptions{IfMatch: oldVersion})
if errors.Is(err, kiwikv.ErrConflict) {
	// someone saved first: read again and retry
}
var e *kiwikv.Error
if errors.As(err, &e) && errors.Is(err, kiwikv.ErrRateLimited) {
	// wait e.RetryAfter
}
```

A read-only key gets `ErrReadOnly` (403) on every write.

## AI agents without a key

An agent or script can ask its person for a key with an approve link:

```go
got, err := kiwikv.Connect(ctx, "My agent", func(r kiwikv.ConnectRequest) error {
	fmt.Printf("Open %s and approve code %s\n", r.URL, r.Code)
	return nil
})
// save got.APIKey for next time
got.Client.Put(ctx, "hello", "from the agent", nil)
```

The person signs in, checks the code and presses Approve; `Connect` then answers with a working client. It fails if they deny or the code expires (10 minutes).

## Options

```go
kiwikv.New("kiwi_…",
	kiwikv.WithBaseURL("https://api.kiwikv.my.id"), // the default
	kiwikv.WithHTTPClient(&http.Client{Timeout: 10 * time.Second}),
)
```

Many goroutines can share one client. Calls last as long as their `ctx` allows. `kv.Do(ctx, method, path, body, header)` sends any other call with your key and returns the raw response.

Docs: https://kiwikv.my.id/docs · API reference: https://kiwikv.my.id/api-reference

## Example

[examples/visits](examples/visits/main.go): counts visits in parallel, and lets one worker at a time write the report.

## Development

```sh
go vet ./...
go test ./...
```

The tests use a small fake server. With `KIWI_KEY` and `KIWI_URL` set they also run against that service, writing and deleting keys that start with `sdk-test-`.

Bugs and ideas: https://github.com/kiwikvhq/kiwikv-go/issues

## Releasing

1. Change `Version` in `kiwikv.go`.
2. Tag the commit (`v0.1.0`): Go takes the version from the tag, and it can't be changed afterwards.

## License

MIT
