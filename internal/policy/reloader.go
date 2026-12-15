// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/log"
	"github.com/fsnotify/fsnotify"
)

const defaultDebounce = 100 * time.Millisecond

// Reloader loads a HuJSON policy file and atomically hot-reloads it on file
// changes (via fsnotify watching the parent directory so atomic renames work)
// or explicit Reload() calls (such as on SIGHUP) without restarting the server.
type Reloader struct {
	path     string
	baseName string
	current  atomic.Pointer[Policy]
	mu       sync.Mutex
	lastHash [32]byte
	watcher  *fsnotify.Watcher
	debounce time.Duration
	stopCh   chan struct{}
	doneCh   chan struct{}
	closed   atomic.Bool
}

// NewReloader loads filePath immediately (failing if missing or invalid) and
// starts an fsnotify watcher on its parent directory.
func NewReloader(ctx context.Context, filePath string, debounce time.Duration) (*Reloader, error) {
	if debounce <= 0 {
		debounce = defaultDebounce
	}
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, fmt.Errorf("resolve policy path %s: %w", filePath, err)
	}

	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}
	if err := w.Add(filepath.Dir(absPath)); err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("watch policy dir %s: %w", filepath.Dir(absPath), err)
	}

	r := &Reloader{
		path:     absPath,
		baseName: filepath.Base(absPath),
		watcher:  w,
		debounce: debounce,
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	if err := r.Reload(); err != nil {
		_ = w.Close()
		return nil, err
	}

	go r.watchLoop(ctx)
	return r, nil
}

// Current returns the active validated policy.
func (r *Reloader) Current() *Policy {
	if r == nil {
		return nil
	}
	return r.current.Load()
}

// Reload reads and parses the policy file, swapping it in atomically if valid
// and changed. On read or parse failure, the previous policy remains active.
func (r *Reloader) Reload() error {
	_, err := r.reloadChecked()
	return err
}

func (r *Reloader) reloadChecked() (bool, error) {
	data, err := os.ReadFile(r.path)
	if err != nil {
		return false, fmt.Errorf("read policy %s: %w", r.path, err)
	}
	sum := sha256.Sum256(data)

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.current.Load() != nil && sum == r.lastHash {
		return false, nil
	}
	pol, err := Parse(data)
	if err != nil {
		return false, fmt.Errorf("parse policy %s: %w", r.path, err)
	}
	pol.warnIgnored(r.path)
	r.current.Store(pol)
	r.lastHash = sum
	return true, nil
}

func (r *Reloader) watchLoop(ctx context.Context) {
	defer close(r.doneCh)
	defer func() { _ = r.watcher.Close() }()

	var timer *time.Timer
	var timerC <-chan time.Time

	trigger := func() {
		if timer == nil {
			timer = time.NewTimer(r.debounce)
			timerC = timer.C
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(r.debounce)
		}
	}

	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-r.stopCh:
			if timer != nil {
				timer.Stop()
			}
			return
		case ev, ok := <-r.watcher.Events:
			if !ok {
				return
			}
			if filepath.Base(ev.Name) != r.baseName {
				continue
			}
			if ev.Has(fsnotify.Write) || ev.Has(fsnotify.Create) || ev.Has(fsnotify.Rename) {
				trigger()
			}
		case err, ok := <-r.watcher.Errors:
			if !ok {
				return
			}
			log.Warn("policy watcher error", "path", r.path, "err", err)
		case <-timerC:
			timerC = nil
			timer = nil
			changed, err := r.reloadChecked()
			if err != nil {
				log.Warn("policy reload failed; keeping previous policy", "path", r.path, "err", err)
			} else if changed {
				log.Info("policy reloaded", "path", r.path)
			}
		}
	}
}

// Close stops the fsnotify watcher goroutine.
func (r *Reloader) Close() {
	if r == nil {
		return
	}
	if r.closed.CompareAndSwap(false, true) {
		close(r.stopCh)
		<-r.doneCh
	}
}
