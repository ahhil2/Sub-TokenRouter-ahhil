package requestcapture

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

func TestArchivePreservesLimitsAndFailedWrites(t *testing.T) {
	root := filepath.Join(t.TempDir(), "archive")
	a := NewArchive(root)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("123456789"))
	require.Same(t, http.DefaultClient, Client(req.Context(), http.DefaultClient, 0))
	require.NoDirExists(t, root)
	ctx := context.WithValue(req.Context(), telemetry.RequestID, telemetry.NewRequestID())
	entry, finish := a.Begin(req.WithContext(ctx), nil)
	limited := http.MaxBytesReader(httptest.NewRecorder(), entry.Body, 3)
	data, err := io.ReadAll(limited)
	require.Equal(t, "123", string(data))
	var limit *http.MaxBytesError
	require.ErrorAs(t, err, &limit)
	finish(0, 413)
	s := FromContext(entry.Context())
	read := archiveReader(t, root, s.dir)
	var meta message
	require.NoError(t, json.Unmarshal(read("ingress.json.age"), &meta))
	require.False(t, meta.Body.Complete)
	require.Less(t, meta.Body.Bytes, int64(9))
	require.Equal(t, int64(4), meta.Body.Bytes)
	require.Equal(t, "1234", string(read(meta.Body.File)))
	require.Equal(t, "a=1;b=2&to%6ben=%5Bcredential%5D&z=%2F&z=+", safeQuery("a=1;b=2&to%6ben=secret-value&z=%2F&z=+"))
	require.Equal(t, "base64:/w==", safeField("X-Bytes", "\xff"))
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	require.NoError(t, os.WriteFile(blocked, []byte("file"), 0o600))
	original := req.WithContext(ctx)
	unchanged, failed := NewArchive(blocked).Begin(original, nil)
	require.Same(t, original, unchanged)
	require.Nil(t, failed)
}

func TestConcurrentKeyCreationAndRetention(t *testing.T) {
	root := filepath.Join(t.TempDir(), "archive")
	const count = 12
	var workers sync.WaitGroup
	sessions := make(chan *Session, count)
	for range count {
		workers.Go(func() {
			ctx := context.WithValue(t.Context(), telemetry.RequestID, telemetry.NewRequestID())
			req, finish := NewArchive(root).Begin(httptest.NewRequestWithContext(ctx, "GET", "/", nil), nil)
			if finish == nil {
				t.Error("capture failed")
				return
			}
			finish(0, 200)
			sessions <- FromContext(req.Context())
		})
	}
	workers.Wait()
	close(sessions)
	for session := range sessions {
		var record message
		require.NoError(t, json.Unmarshal(archiveReader(t, root, session.dir)("ingress.json.age"), &record))
		require.Equal(t, session.id, record.RequestID)
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -30)
	old := filepath.Join(root, cutoff.AddDate(0, 0, -1).Format(time.DateOnly))
	keep := filepath.Join(root, cutoff.Format(time.DateOnly))
	require.NoError(t, os.Mkdir(old, 0o700))
	require.NoError(t, os.Mkdir(keep, 0o700))
	require.NoError(t, NewArchive(root).Prune(t.Context(), cutoff))
	require.NoDirExists(t, old)
	require.DirExists(t, keep)
	require.FileExists(t, filepath.Join(root, "identity.txt"))
}
