package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// msiRelease knows whether the Windows installer can be downloaded, so that
// the console never links to a file that is not there. Once seen it stays:
// releases replace the file and do not take it away.
type msiRelease struct {
	url string // core.HelperMSI unless a test sets it

	mu    sync.Mutex
	there bool
	asked time.Time
}

func (m *msiRelease) published(ctx context.Context) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.there || time.Since(m.asked) < time.Minute {
		return m.there
	}
	m.asked = time.Now()
	url := m.url
	if url == "" {
		url = core.HelperMSI
	}
	// Somebody waits for the command to appear.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return false
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	m.there = res.StatusCode == http.StatusOK
	return m.there
}
