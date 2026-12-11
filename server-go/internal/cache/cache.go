// Package cache: the short-lived memo for slow upstream answers, the cache epoch every /v1 answer carries
// (x-cache-epoch: the app drops its whole query cache when it changes) and the remote app config (x-config-version).
// Same behaviour as server/src/cacheControl.ts + appConfig.ts.
package cache

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// ---------- memo ----------

type entry struct {
	at    time.Time
	ttl   time.Duration
	done  chan struct{}
	value any
	err   error
}

var (
	mu   sync.Mutex
	memo = map[string]*entry{}
)

// Remember returns the cached value for key if younger than ttl; otherwise runs fn once (concurrent callers wait
// for the same run). Errors are not cached.
func Remember[T any](key string, ttl time.Duration, fn func() (T, error)) (T, error) {
	mu.Lock()
	if e, ok := memo[key]; ok && time.Since(e.at) < e.ttl {
		mu.Unlock()
		<-e.done
		if e.err == nil {
			if v, ok := e.value.(T); ok {
				return v, nil
			}
		} else {
			var zero T
			return zero, e.err
		}
	} else {
		mu.Unlock()
	}
	e := &entry{at: time.Now(), ttl: ttl, done: make(chan struct{})}
	mu.Lock()
	memo[key] = e
	if len(memo) > 5000 {
		for k, v := range memo {
			if time.Since(v.at) > v.ttl {
				delete(memo, k)
			}
		}
	}
	mu.Unlock()
	v, err := fn()
	e.value, e.err = v, err
	close(e.done)
	if err != nil {
		mu.Lock()
		if memo[key] == e {
			delete(memo, key)
		}
		mu.Unlock()
	}
	return v, err
}

// Forget drops one key.
func Forget(key string) {
	mu.Lock()
	delete(memo, key)
	mu.Unlock()
}

var clearers []func()

// OnClear registers another cache to empty on ClearAll.
func OnClear(fn func()) { clearers = append(clearers, fn) }

// ---------- epoch + app config ----------

var (
	dataDir   string
	stateMu   sync.Mutex
	epoch     = 1
	overrides = map[string]any{}
	version   = 1
)

// Defaults of the remote config (keys and meaning as in server/src/appConfig.ts).
func Defaults() map[string]any {
	return map[string]any{
		"cacheMaxAgeSec":         nil,
		"defaultSources":         []string{"nyaa", "animetosho", "mikan", "dmhy", "prowlarr"},
		"aiOrb":                  true,
		"hiddenDiscoverSections": []string{},
	}
}

func Load(dir string) {
	dataDir = dir
	if b, err := os.ReadFile(filepath.Join(dir, "cache-control.json")); err == nil {
		var s struct{ Epoch int }
		if json.Unmarshal(b, &s) == nil && s.Epoch > 0 {
			epoch = s.Epoch
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "app-config.json")); err == nil {
		var s struct {
			Version   int            `json:"version"`
			Overrides map[string]any `json:"overrides"`
		}
		if json.Unmarshal(b, &s) == nil {
			if s.Version > 0 {
				version = s.Version
			}
			for k, v := range s.Overrides {
				if validate(k, v) == nil {
					overrides[k] = v
				} else {
					slog.Warn("stored override dropped", "mod", "app-config", "key", k)
				}
			}
		}
	}
}

func validate(k string, v any) error {
	switch k {
	case "cacheMaxAgeSec":
		if v == nil {
			return nil
		}
		f, ok := v.(float64)
		if !ok || f < 10 || f > 30*86400 || f != float64(int(f)) {
			return fmt.Errorf("cacheMaxAgeSec 需要 10–2592000 的整数")
		}
	case "aiOrb":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("aiOrb 需要 true/false")
		}
	case "defaultSources", "hiddenDiscoverSections":
		arr, ok := v.([]any)
		if !ok || len(arr) > 40 {
			return fmt.Errorf("%s 需要字符串数组", k)
		}
		for _, x := range arr {
			if s, ok := x.(string); !ok || len(s) > 40 {
				return fmt.Errorf("%s 需要字符串数组", k)
			}
		}
	default:
		return fmt.Errorf("没有这个配置项：%s", k)
	}
	return nil
}

// Values = defaults + overrides.
func Values() map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	out := Defaults()
	for k, v := range overrides {
		out[k] = v
	}
	return out
}

func View() map[string]any {
	stateMu.Lock()
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	v := version
	stateMu.Unlock()
	return map[string]any{"version": v, "values": Values(), "overridden": keys, "defaults": Defaults()}
}

func Update(set map[string]any, unset []string) (map[string]any, error) {
	for k, v := range set {
		if err := validate(k, v); err != nil {
			return nil, err
		}
	}
	stateMu.Lock()
	for _, k := range unset {
		delete(overrides, k)
	}
	def := Defaults()
	for k, v := range set {
		a, _ := json.Marshal(v)
		b, _ := json.Marshal(def[k])
		if string(a) == string(b) {
			delete(overrides, k)
		} else {
			overrides[k] = v
		}
	}
	version++
	b, _ := json.MarshalIndent(map[string]any{"version": version, "overrides": overrides}, "", " ")
	stateMu.Unlock()
	_ = os.MkdirAll(dataDir, 0o755)
	if err := os.WriteFile(filepath.Join(dataDir, "app-config.json"), b, 0o644); err != nil {
		return nil, err
	}
	slog.Info("app config updated", "mod", "app-config", "version", version)
	return View(), nil
}

// Headers for every /v1 answer.
func Headers() map[string]string {
	stateMu.Lock()
	defer stateMu.Unlock()
	h := map[string]string{"x-cache-epoch": strconv.Itoa(epoch), "x-config-version": strconv.Itoa(version)}
	if f, ok := overrides["cacheMaxAgeSec"].(float64); ok && f > 0 {
		h["x-cache-max-age"] = strconv.Itoa(int(f))
	}
	return h
}

func Status() map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	return map[string]any{"epoch": epoch, "maxAge": overrides["cacheMaxAgeSec"]}
}

// ClearAll empties this server's caches and bumps the epoch so every app drops its own.
func ClearAll(by string) map[string]any {
	mu.Lock()
	memo = map[string]*entry{}
	mu.Unlock()
	for _, fn := range clearers {
		fn()
	}
	stateMu.Lock()
	epoch++
	b, _ := json.Marshal(map[string]int{"epoch": epoch})
	stateMu.Unlock()
	_ = os.MkdirAll(dataDir, 0o755)
	_ = os.WriteFile(filepath.Join(dataDir, "cache-control.json"), b, 0o644)
	slog.Info("caches cleared", "mod", "cache", "by", by)
	return Status()
}
