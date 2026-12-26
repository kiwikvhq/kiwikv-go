// Command visits counts visits in parallel, and lets one worker at a time
// write the report.
//
//	KIWI_KEY=kiwi_… go run ./examples/visits
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	kiwikv "github.com/kiwikvhq/kiwikv-go"
)

func main() {
	var opts []kiwikv.Option
	if u := os.Getenv("KIWI_URL"); u != "" {
		opts = append(opts, kiwikv.WithBaseURL(u))
	}
	kv, err := kiwikv.New(os.Getenv("KIWI_KEY"), opts...)
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	const visits, lock = "example.visits", "example.report-lock"
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := kv.Incr(ctx, visits, 1, nil); err != nil {
				log.Print(err)
			}
		}()
	}
	wg.Wait()

	for worker := 1; worker <= 2; worker++ {
		// The lock frees itself after a minute, even if its worker stops.
		_, err := kv.Put(ctx, lock, worker, &kiwikv.PutOptions{OnlyIfNew: true, ExpiresIn: time.Minute})
		if errors.Is(err, kiwikv.ErrConflict) {
			fmt.Printf("Worker %d: someone else has the report\n", worker)
			continue
		}
		if err != nil {
			log.Fatal(err)
		}
		total, err := kv.Get(ctx, visits)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("Worker %d: %s visits\n", worker, total)
	}

	for _, key := range []string{visits, lock} {
		if err := kv.Delete(ctx, key); err != nil {
			log.Print(err)
		}
	}
}
