package webserver

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	jsoniter "github.com/json-iterator/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybertec-postgresql/pgwatch/v7/internal/testutil"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
)

const (
	woStored = "postgresql://pgwatch:secret@db1:5432/app?sslmode=require"
	woHeld   = "postgresql://pgwatch:xxxxx@db1:5432/app?sslmode=require"
)

type woStore struct {
	srcs    sources.Sources
	updated *sources.Source
	created *sources.Source
}

func newWriteOnlyServer(on bool, srcs ...sources.Source) (*WebUIServer, *woStore) {
	st := &woStore{srcs: srcs}
	return &WebUIServer{
		CmdOpts: CmdOpts{WebWriteOnlyPasswords: on},
		sourcesReaderWriter: &testutil.MockSourcesReaderWriter{
			GetSourcesFunc: func() (sources.Sources, error) { return st.srcs, nil },
			UpdateSourceFunc: func(md sources.Source) error {
				st.updated = &md
				return nil
			},
			CreateSourceFunc: func(md sources.Source) error {
				st.created = &md
				return nil
			},
		},
	}, st
}

func doPut(ts *WebUIServer, src sources.Source) (int, string) {
	b, _ := jsoniter.ConfigFastest.Marshal(src)
	w := httptest.NewRecorder()
	ts.handleSourceItem(w, newSourceItemRequest(http.MethodPut, src.Name, bytes.NewReader(b)))
	return w.Code, w.Body.String()
}

func TestWriteOnlyPasswords_Get(t *testing.T) {
	stored := []string{
		"postgresql://pgwatch:secret@db1:5432/app?sslmode=require",
		"postgresql://db1/app?user=pgwatch&password=secret",
		"host=db1 user=pgwatch password='s3 cret' dbname=app",
		"host=db1 user=pgwatch dbname=app",
		"etcd://user:secret@etcd1:2379/service/batman",
		"not a connection string at all",
		`host=db1 password='it\'s a secret'`,
	}
	want := []string{
		"postgresql://pgwatch:xxxxx@db1:5432/app?sslmode=require",
		"postgresql://db1/app?user=pgwatch&password=xxxxx",
		"host=db1 user=pgwatch password=xxxxx dbname=app",
		"host=db1 user=pgwatch dbname=app",
		"etcd://user:xxxxx@etcd1:2379/service/batman",
		"xxxxx",
		"host=db1 password=xxxxx",
	}
	var srcs []sources.Source
	for i, cs := range stored {
		srcs = append(srcs, sources.Source{Name: fmt.Sprint("s", i), ConnStr: cs})
	}

	t.Run("on", func(t *testing.T) {
		ts, _ := newWriteOnlyServer(true, srcs...)

		w := httptest.NewRecorder()
		ts.handleSources(w, httptest.NewRequest(http.MethodGet, "/source", nil))
		require.Equal(t, http.StatusOK, w.Code)
		assert.NotContains(t, w.Body.String(), "secret")
		var got []sources.Source
		require.NoError(t, jsoniter.ConfigFastest.Unmarshal(w.Body.Bytes(), &got))
		for i := range want {
			assert.Equal(t, want[i], got[i].ConnStr)
		}

		for i := range want {
			w = httptest.NewRecorder()
			ts.handleSourceItem(w, newSourceItemRequest(http.MethodGet, srcs[i].Name, nil))
			require.Equal(t, http.StatusOK, w.Code)
			assert.NotContains(t, w.Body.String(), "secret")
			var one sources.Source
			require.NoError(t, jsoniter.ConfigFastest.Unmarshal(w.Body.Bytes(), &one))
			assert.Equal(t, want[i], one.ConnStr)
		}
		assert.Equal(t, stored[0], srcs[0].ConnStr, "the stored list is not modified")
	})

	t.Run("off", func(t *testing.T) {
		ts, _ := newWriteOnlyServer(false, srcs...)
		w := httptest.NewRecorder()
		ts.handleSources(w, httptest.NewRequest(http.MethodGet, "/source", nil))
		var got []sources.Source
		require.NoError(t, jsoniter.ConfigFastest.Unmarshal(w.Body.Bytes(), &got))
		for i := range stored {
			assert.Equal(t, stored[i], got[i].ConnStr)
		}
	})
}

func TestWriteOnlyPasswords_Put(t *testing.T) {
	existing := sources.Source{Name: "db1", ConnStr: woStored, Group: "g"}

	t.Run("off stores the placeholder", func(t *testing.T) {
		ts, st := newWriteOnlyServer(false, existing)
		code, _ := doPut(ts, sources.Source{Name: "db1", ConnStr: woHeld})
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, woHeld, st.updated.ConnStr)
	})

	t.Run("get then put keeps the password", func(t *testing.T) {
		ts, st := newWriteOnlyServer(true, existing)
		w := httptest.NewRecorder()
		ts.handleSourceItem(w, newSourceItemRequest(http.MethodGet, "db1", nil))
		var got sources.Source
		require.NoError(t, jsoniter.ConfigFastest.Unmarshal(w.Body.Bytes(), &got))
		got.Group = "other"
		code, _ := doPut(ts, got)
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, woStored, st.updated.ConnStr)
		assert.Equal(t, "other", st.updated.Group)
	})

	tests := []struct {
		name, connStr, stored string
		code                  int
		msg                   string
	}{
		{"kept", woHeld, woStored, 200, woStored},
		{"replaced", "postgresql://pgwatch:new-secret@db1:5432/app?sslmode=require", woStored, 200, "postgresql://pgwatch:new-secret@db1:5432/app?sslmode=require"},
		{"removed", "postgresql://pgwatch@db1:5432/app?sslmode=require", woStored, 200, "postgresql://pgwatch@db1:5432/app?sslmode=require"},
		{"other host", "postgresql://pgwatch:xxxxx@other:5432/app?sslmode=require", woStored, 400, "re-enter the password when the connection string changes"},
		{"placeholder alone", "xxxxx", woStored, 200, woStored},
		{"no stored password", woHeld, "postgresql://pgwatch@db1:5432/app?sslmode=require", 400, "no stored password to keep"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts, st := newWriteOnlyServer(true, sources.Source{Name: "db1", ConnStr: tt.stored})
			code, body := doPut(ts, sources.Source{Name: "db1", ConnStr: tt.connStr})
			assert.Equal(t, tt.code, code)
			if tt.code == http.StatusOK {
				assert.Equal(t, tt.msg, st.updated.ConnStr)
				return
			}
			assert.Contains(t, body, tt.msg)
			assert.Nil(t, st.updated)
		})
	}

	t.Run("unknown source", func(t *testing.T) {
		ts, st := newWriteOnlyServer(true)
		code, body := doPut(ts, sources.Source{Name: "db1", ConnStr: woHeld})
		assert.Equal(t, http.StatusBadRequest, code)
		assert.Contains(t, body, "no stored password to keep")
		assert.Nil(t, st.updated)
	})

	t.Run("password without placeholder needs no lookup", func(t *testing.T) {
		ts := &WebUIServer{
			CmdOpts: CmdOpts{WebWriteOnlyPasswords: true},
			sourcesReaderWriter: &testutil.MockSourcesReaderWriter{
				UpdateSourceFunc: func(sources.Source) error { return nil },
			},
		}
		code, _ := doPut(ts, sources.Source{Name: "db1", ConnStr: "postgresql://u:pw@db1/app"})
		assert.Equal(t, http.StatusOK, code)
	})
}

func TestWriteOnlyPasswords_Post(t *testing.T) {
	post := func(ts *WebUIServer, connStr string) (int, string) {
		b, _ := jsoniter.ConfigFastest.Marshal(sources.Source{Name: "new", ConnStr: connStr})
		w := httptest.NewRecorder()
		ts.handleSources(w, httptest.NewRequest(http.MethodPost, "/source", bytes.NewReader(b)))
		return w.Code, w.Body.String()
	}

	for _, cs := range []string{woHeld, "xxxxx", "host=db1 password=xxxxx", "postgresql://db1/app?sslpassword=xxxxx"} {
		ts, st := newWriteOnlyServer(true)
		code, body := post(ts, cs)
		assert.Equal(t, http.StatusBadRequest, code, cs)
		assert.Contains(t, body, "ConnStr contains the password placeholder")
		assert.Nil(t, st.created)
	}

	ts, st := newWriteOnlyServer(true)
	code, _ := post(ts, woStored)
	assert.Equal(t, http.StatusCreated, code)
	assert.Equal(t, woStored, st.created.ConnStr)

	ts, st = newWriteOnlyServer(false)
	code, _ = post(ts, woHeld)
	assert.Equal(t, http.StatusCreated, code)
	assert.Equal(t, woHeld, st.created.ConnStr)
}

// fakePG answers a Postgres startup with a cleartext password request and
// reports the password the client sent.
func fakePG(t *testing.T) (addr string, password <-chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	ch := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var n uint32
		if binary.Read(c, binary.BigEndian, &n) != nil {
			return
		}
		_, _ = io.CopyN(io.Discard, c, int64(n)-4)
		_, _ = c.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 3})
		typ := make([]byte, 1)
		if _, err = io.ReadFull(c, typ); err != nil || binary.Read(c, binary.BigEndian, &n) != nil {
			return
		}
		pw := make([]byte, n-4)
		_, _ = io.ReadFull(c, pw)
		ch <- strings.TrimRight(string(pw), "\x00")
		msg := []byte("SERROR\x00C28P01\x00Mnope\x00\x00")
		_, _ = c.Write(append([]byte{'E'}, binary.BigEndian.AppendUint32(nil, uint32(len(msg)+4))...))
		_, _ = c.Write(msg)
	}()
	return ln.Addr().String(), ch
}

func TestWriteOnlyPasswords_TestConnect(t *testing.T) {
	post := func(ts *WebUIServer, query, body string) (int, string) {
		w := httptest.NewRecorder()
		ts.handleTestConnect(w, httptest.NewRequest(http.MethodPost, "/test-connect"+query, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}

	t.Run("stored password is used", func(t *testing.T) {
		addr, pw := fakePG(t)
		ts, _ := newWriteOnlyServer(true, sources.Source{Name: "db1", ConnStr: "postgresql://pgwatch:secret@" + addr + "/app?sslmode=disable"})
		code, body := post(ts, "?source=db1", "postgresql://pgwatch:xxxxx@"+addr+"/app?sslmode=disable")
		assert.Equal(t, http.StatusBadRequest, code) // the fake server refuses the login
		assert.Contains(t, body, "nope")
		assert.Equal(t, "secret", <-pw)
	})

	ts, _ := newWriteOnlyServer(true, sources.Source{Name: "db1", ConnStr: woStored})

	t.Run("other host", func(t *testing.T) {
		code, body := post(ts, "?source=db1", "postgresql://pgwatch:xxxxx@other:5432/app?sslmode=require")
		assert.Equal(t, http.StatusBadRequest, code)
		assert.Contains(t, body, "re-enter the password when the connection string changes")
	})

	t.Run("unknown source", func(t *testing.T) {
		code, _ := post(ts, "?source=nope", woHeld)
		assert.Equal(t, http.StatusNotFound, code)
	})

	t.Run("without source the body is used as it is", func(t *testing.T) {
		addr, pw := fakePG(t)
		code, _ := post(ts, "", "postgresql://pgwatch:xxxxx@"+addr+"/app?sslmode=disable")
		assert.Equal(t, http.StatusBadRequest, code)
		assert.Equal(t, "xxxxx", <-pw)
	})
}
