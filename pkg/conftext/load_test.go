package conftext

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/caddyserver/caddy/v2"
)

// benchT is the subset of *testing.T and *testing.B the helpers need.
type benchT interface {
	Helper()
	TempDir() string
	Fatal(args ...any)
}

// benchRoot builds a docroot with n .cft documents and returns its path.
func benchRoot(t benchT, n int) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "guides")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		body := "---\ntitle: Doc " + strconv.Itoa(i) + "\n---\nbody " + strconv.Itoa(i) + "\n"
		if err := os.WriteFile(filepath.Join(dir, "doc"+strconv.Itoa(i)+".cft"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func benchFuncs(t benchT, root string) *ConftextFunctions {
	t.Helper()
	m := &ConftextFunctions{Root: root}
	if err := m.Provision(caddy.Context{}); err != nil {
		t.Fatal(err)
	}
	return m
}

// BenchmarkConftextReadCacheHit measures a read served from the ModTime cache.
func BenchmarkConftextReadCacheHit(b *testing.B) {
	root := benchRoot(b, 1)
	m := benchFuncs(b, root)
	fn := m.CustomTemplateFunctions()["conftextRead"].(func(string) (map[string]any, error))
	if _, err := fn("guides/doc0.cft"); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := fn("guides/doc0.cft"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkConftextReadCacheMiss measures a read that must hit disk and parse.
func BenchmarkConftextReadCacheMiss(b *testing.B) {
	root := benchRoot(b, 1)
	m := benchFuncs(b, root)
	fn := m.CustomTemplateFunctions()["conftextRead"].(func(string) (map[string]any, error))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.cache.Delete(filepath.Join(root, "guides", "doc0.cft"))
		if _, err := fn("guides/doc0.cft"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkConftextList measures listing a warm directory of n documents.
func BenchmarkConftextList(b *testing.B) {
	for _, n := range []int{8, 64, 256} {
		b.Run(fmt.Sprintf("docs%d", n), func(b *testing.B) {
			root := benchRoot(b, n)
			m := benchFuncs(b, root)
			fn := m.CustomTemplateFunctions()["conftextList"].(func(string, ...string) (map[string]any, error))
			if _, err := fn("guides"); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := fn("guides"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkConftextListCold measures listing with both caches emptied every
// time, so it reports the true rebuild cost.
func BenchmarkConftextListCold(b *testing.B) {
	root := benchRoot(b, 64)
	m := benchFuncs(b, root)
	fn := m.CustomTemplateFunctions()["conftextList"].(func(string, ...string) (map[string]any, error))
	clearCaches := func() {
		m.cache.Range(func(k, _ any) bool {
			m.cache.Delete(k)
			return true
		})
	}
	clearCaches()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		clearCaches()
		if _, err := fn("guides"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkConftextParse measures parsing a string with no file or cache.
func BenchmarkConftextParse(b *testing.B) {
	const doc = "---\ntitle: Bench\n---\nbody text\n"
	m := benchFuncs(b, b.TempDir())
	fn := m.CustomTemplateFunctions()["conftextParse"].(func(string) (map[string]any, error))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := fn(doc); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkConftextWriteSerial measures writes through the per-path lock.
func BenchmarkConftextWriteSerial(b *testing.B) {
	root := benchRoot(b, 1)
	m := benchFuncs(b, root)
	fn := m.CustomTemplateFunctions()["conftextWrite"].(func(string, map[string]any) (bool, error))
	doc := map[string]any{"title": "Bench"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := fn("guides/doc0.cft", doc); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkConftextWriteParallel measures lock contention on one shared path.
func BenchmarkConftextWriteParallel(b *testing.B) {
	root := benchRoot(b, 1)
	m := benchFuncs(b, root)
	fn := m.CustomTemplateFunctions()["conftextWrite"].(func(string, map[string]any) (bool, error))
	doc := map[string]any{"title": "Bench"}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := fn("guides/doc0.cft", doc); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkConftextReadParallel measures concurrent cache hits and clones.
func BenchmarkConftextReadParallel(b *testing.B) {
	root := benchRoot(b, 64)
	m := benchFuncs(b, root)
	fn := m.CustomTemplateFunctions()["conftextRead"].(func(string) (map[string]any, error))
	for i := 0; i < 64; i++ {
		if _, err := fn("guides/doc" + strconv.Itoa(i) + ".cft"); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			name := "guides/doc" + strconv.Itoa(i%64) + ".cft"
			if _, err := fn(name); err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
}

// TestLoadConcurrentReadWrite exercises the cache and write lock together under
// the race detector: readers clone while a writer replaces the same document.
func TestLoadConcurrentReadWrite(t *testing.T) {
	root := benchRoot(t, 8)
	m := benchFuncs(t, root)
	funcs := m.CustomTemplateFunctions()
	read := funcs["conftextRead"].(func(string) (map[string]any, error))
	write := funcs["conftextWrite"].(func(string, map[string]any) (bool, error))
	list := funcs["conftextList"].(func(string, ...string) (map[string]any, error))

	const workers = 16
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			name := "guides/doc" + strconv.Itoa(n%8) + ".cft"
			for i := 0; i < 200; i++ {
				if i%5 == 0 {
					if _, err := write(name, map[string]any{"title": fmt.Sprintf("w%d-%d", n, i)}); err != nil {
						t.Errorf("write %s: %v", name, err)
						return
					}
					continue
				}
				doc, err := read(name)
				if err != nil {
					t.Errorf("read %s: %v", name, err)
					return
				}
				// a clone must never be mutated by another goroutine
				if title, ok := doc["title"].(string); ok {
					doc["title"] = title + "!"
				}
				if _, err := list("guides"); err != nil {
					t.Errorf("list: %v", err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
}
