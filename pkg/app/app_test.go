package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/cmdopts"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/log"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sinks"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/webserver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newOptions returns options that start a collector without touching any
// database: the built-in metrics, an empty source list and a file sink.
func newOptions(t *testing.T) *cmdopts.Options {
	t.Helper()
	dir := t.TempDir()
	sourcesYaml := filepath.Join(dir, "sources.yaml")
	require.NoError(t, os.WriteFile(sourcesYaml, []byte("[]\n"), 0644))
	return &cmdopts.Options{
		Sources: sources.CmdOpts{Sources: sourcesYaml, Refresh: 120},
		Sinks:   sinks.CmdOpts{Sinks: []string{"jsonfile://" + filepath.Join(dir, "out.json")}},
		Logging: log.CmdOpts{LogLevel: "error"},
		WebUI:   webserver.CmdOpts{WebDisable: webserver.WebDisableAll},
	}
}

func TestNew(t *testing.T) {
	t.Run("nil options", func(t *testing.T) {
		a, err := New(context.Background(), nil)
		assert.Error(t, err)
		assert.Nil(t, a)
	})

	t.Run("accessors", func(t *testing.T) {
		opts := newOptions(t)
		a, err := New(context.Background(), opts)
		require.NoError(t, err)
		assert.Same(t, opts, a.Options())
		assert.NotNil(t, a.Logger())
		assert.False(t, a.Ready(), "not ready before Run")
	})
}

type stubReaper struct{ srcs sources.SourceConns }

func (s *stubReaper) Reap(context.Context)                  {}
func (s *stubReaper) Ready() bool                           { return true }
func (s *stubReaper) MonitoredSources() sources.SourceConns { return s.srcs }

func TestApp_MonitoredSources(t *testing.T) {
	t.Run("nil without a reaper", func(t *testing.T) {
		assert.Nil(t, (&App{}).MonitoredSources())
	})

	t.Run("delegates to the reaper", func(t *testing.T) {
		srcs := sources.SourceConns{sources.NewDbConn(sources.Source{Name: "db"})}
		a := &App{reaper: &stubReaper{srcs: srcs}}
		assert.Equal(t, srcs, a.MonitoredSources())
	})

	t.Run("nil before Run", func(t *testing.T) {
		a, err := New(context.Background(), newOptions(t))
		require.NoError(t, err)
		assert.Nil(t, a.MonitoredSources())
	})
}

func TestRun_ExitCodes(t *testing.T) {
	t.Run("ExitCodeConfigError on config readers", func(t *testing.T) {
		opts := newOptions(t)
		opts.Sources.Sources = filepath.Join(t.TempDir(), "no-such-file.yaml")
		a, err := New(context.Background(), opts)
		require.NoError(t, err)
		assert.Equal(t, int(cmdopts.ExitCodeConfigError), a.Run(context.Background()))
	})

	t.Run("ExitCodeConfigError on sink writer", func(t *testing.T) {
		opts := newOptions(t)
		opts.Sinks.Sinks = []string{"foboo"}
		a, err := New(context.Background(), opts)
		require.NoError(t, err)
		assert.Equal(t, int(cmdopts.ExitCodeConfigError), a.Run(context.Background()))
	})

	t.Run("ExitCodeUpgradeError on pending migration", func(t *testing.T) {
		a, err := New(context.Background(), newOptions(t))
		require.NoError(t, err)
		a.needsUpgrade = func() (bool, error) { return true, nil }
		assert.Equal(t, int(cmdopts.ExitCodeUpgradeError), a.Run(context.Background()))
	})

	t.Run("ExitCodeUpgradeError on failed schema check", func(t *testing.T) {
		a, err := New(context.Background(), newOptions(t))
		require.NoError(t, err)
		a.needsUpgrade = func() (bool, error) { return false, errors.New("schema check failed") }
		assert.Equal(t, int(cmdopts.ExitCodeUpgradeError), a.Run(context.Background()))
	})

	t.Run("ExitCodeWebUIError on unusable address", func(t *testing.T) {
		opts := newOptions(t)
		opts.WebUI = webserver.CmdOpts{WebDisable: webserver.WebDisableUI, WebAddr: "localhost:-42"}
		a, err := New(context.Background(), opts)
		require.NoError(t, err)
		assert.Equal(t, int(cmdopts.ExitCodeWebUIError), a.Run(context.Background()))
	})

	t.Run("ExitCodeWebUIError without a UI provider", func(t *testing.T) {
		opts := newOptions(t)
		opts.WebUI = webserver.CmdOpts{WebAddr: "localhost:0"}
		a, err := New(context.Background(), opts)
		require.NoError(t, err)
		assert.Equal(t, int(cmdopts.ExitCodeWebUIError), a.Run(context.Background()))
	})

	t.Run("ExitCodeFatalError on panic", func(t *testing.T) {
		a, err := New(context.Background(), newOptions(t))
		require.NoError(t, err)
		a.needsUpgrade = func() (bool, error) { panic("boom") }
		assert.Equal(t, int(cmdopts.ExitCodeFatalError), a.Run(context.Background()))
	})

	t.Run("ExitCodeOK on cancelled context", func(t *testing.T) {
		a, err := New(context.Background(), newOptions(t))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		code := make(chan int, 1)
		go func() { code <- a.Run(ctx) }()
		waitReady(t, a)
		cancel()
		assert.Equal(t, int(cmdopts.ExitCodeOK), waitCode(t, code))
	})

	t.Run("ExitCodeUserCancel on interrupt", func(t *testing.T) {
		if !canSelfSignal {
			t.Skip("the test process cannot signal itself on this platform")
		}
		a, err := New(context.Background(), newOptions(t))
		require.NoError(t, err)
		code := make(chan int, 1)
		go func() { code <- a.Run(context.Background()) }()
		waitReady(t, a) // the signal handler is in place well before this
		require.NoError(t, raiseTerm())
		assert.Equal(t, int(cmdopts.ExitCodeUserCancel), waitCode(t, code))
	})
}

type countingSources struct {
	sources.ReaderWriter
	calls *atomic.Int32
}

func (c countingSources) GetSources() (sources.Sources, error) {
	c.calls.Add(1)
	return c.ReaderWriter.GetSources()
}

type tagMetrics struct{ metrics.ReaderWriter }

func TestRun_WrapReaders(t *testing.T) {
	t.Run("sources wrapper sees reads", func(t *testing.T) {
		var calls atomic.Int32
		a, err := New(context.Background(), newOptions(t), WithSources(func(rw sources.ReaderWriter) sources.ReaderWriter {
			return countingSources{rw, &calls}
		}))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		code := make(chan int, 1)
		go func() { code <- a.Run(ctx) }()
		waitReady(t, a)
		assert.Positive(t, calls.Load())
		cancel()
		waitCode(t, code)
	})

	t.Run("options return the wrapped readers", func(t *testing.T) {
		var calls atomic.Int32
		a, err := New(context.Background(), newOptions(t),
			WithMetrics(func(rw metrics.ReaderWriter) metrics.ReaderWriter { return tagMetrics{rw} }),
			WithSources(func(rw sources.ReaderWriter) sources.ReaderWriter { return countingSources{rw, &calls} }))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		code := make(chan int, 1)
		go func() { code <- a.Run(ctx) }()
		waitReady(t, a)
		assert.IsType(t, tagMetrics{}, a.Options().MetricsReaderWriter)
		assert.IsType(t, countingSources{}, a.Options().SourcesReaderWriter)
		cancel()
		waitCode(t, code)
	})

	t.Run("wrappers run after the schema check", func(t *testing.T) {
		var order []string
		a, err := New(context.Background(), newOptions(t),
			WithMetrics(func(rw metrics.ReaderWriter) metrics.ReaderWriter {
				order = append(order, "wrap")
				return rw
			}))
		require.NoError(t, err)
		a.needsUpgrade = func() (bool, error) {
			order = append(order, "check")
			return false, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		code := make(chan int, 1)
		go func() { code <- a.Run(ctx) }()
		waitReady(t, a)
		cancel()
		waitCode(t, code)
		assert.Equal(t, []string{"check", "wrap"}, order)
	})

	t.Run("wrappers do not run when startup stops", func(t *testing.T) {
		wrap := func(called *bool) (func(metrics.ReaderWriter) metrics.ReaderWriter, func(sources.ReaderWriter) sources.ReaderWriter) {
			return func(rw metrics.ReaderWriter) metrics.ReaderWriter { *called = true; return rw },
				func(rw sources.ReaderWriter) sources.ReaderWriter { *called = true; return rw }
		}
		t.Run("config error", func(t *testing.T) {
			var called bool
			m, s := wrap(&called)
			opts := newOptions(t)
			opts.Sources.Sources = filepath.Join(t.TempDir(), "no-such-file.yaml")
			a, err := New(context.Background(), opts, WithMetrics(m), WithSources(s))
			require.NoError(t, err)
			assert.Equal(t, int(cmdopts.ExitCodeConfigError), a.Run(context.Background()))
			assert.False(t, called)
		})
		t.Run("upgrade error", func(t *testing.T) {
			var called bool
			m, s := wrap(&called)
			a, err := New(context.Background(), newOptions(t), WithMetrics(m), WithSources(s))
			require.NoError(t, err)
			a.needsUpgrade = func() (bool, error) { return true, nil }
			assert.Equal(t, int(cmdopts.ExitCodeUpgradeError), a.Run(context.Background()))
			assert.False(t, called)
		})
	})

	t.Run("nil wrappers keep the readers", func(t *testing.T) {
		a, err := New(context.Background(), newOptions(t), WithMetrics(nil), WithSources(nil))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		code := make(chan int, 1)
		go func() { code <- a.Run(ctx) }()
		waitReady(t, a)
		assert.NotNil(t, a.Options().MetricsReaderWriter)
		assert.NotNil(t, a.Options().SourcesReaderWriter)
		assert.NotPanics(t, func() { _, _ = a.Options().SourcesReaderWriter.GetSources() })
		cancel()
		waitCode(t, code)
	})

	t.Run("the last option wins", func(t *testing.T) {
		var first, second bool
		a, err := New(context.Background(), newOptions(t),
			WithMetrics(func(rw metrics.ReaderWriter) metrics.ReaderWriter { first = true; return rw }),
			WithMetrics(func(rw metrics.ReaderWriter) metrics.ReaderWriter { second = true; return rw }))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		code := make(chan int, 1)
		go func() { code <- a.Run(ctx) }()
		waitReady(t, a)
		cancel()
		waitCode(t, code)
		assert.False(t, first)
		assert.True(t, second)
	})
}

func waitReady(t *testing.T, a *App) {
	t.Helper()
	require.Eventually(t, a.Ready, 10*time.Second, 10*time.Millisecond, "collector should start")
}

func waitCode(t *testing.T, code <-chan int) int {
	t.Helper()
	select {
	case c := <-code:
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
		return -1
	}
}

type stubAuth struct{ webserver.Authenticator }

func TestWithAuthenticator(t *testing.T) {
	a, err := New(context.Background(), newOptions(t))
	require.NoError(t, err)
	assert.Empty(t, a.webserverOptions(), "nothing is forwarded unless set")

	a, err = New(context.Background(), newOptions(t), WithAuthenticator(stubAuth{}))
	require.NoError(t, err)
	assert.Len(t, a.webserverOptions(), 1)
}
