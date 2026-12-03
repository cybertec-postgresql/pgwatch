package sources_test

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
)

const ph = sources.PasswordPlaceholder

func TestRedactConnStr(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"url userinfo", "postgresql://pgwatch:secret@db1:5432/app?sslmode=require", "postgresql://pgwatch:xxxxx@db1:5432/app?sslmode=require"},
		{"url query", "postgresql://db1/app?user=pgwatch&password=secret", "postgresql://db1/app?user=pgwatch&password=xxxxx"},
		{"url sslpassword", "postgresql://db1/app?sslpassword=s3&sslmode=require", "postgresql://db1/app?sslpassword=xxxxx&sslmode=require"},
		{"url encoded key", "postgresql://db1/app?pass%77ord=secret", "postgresql://db1/app?pass%77ord=xxxxx"},
		{"url percent-encoded password", "postgresql://u:p%40ss%3Aw@db1/app", "postgresql://u:xxxxx@db1/app"},
		{"url multiple hosts", "postgresql://u:pw@h1:5432,h2:5433/app", "postgresql://u:xxxxx@h1:5432,h2:5433/app"},
		{"url empty password", "postgresql://u:@db1/app", "postgresql://u:@db1/app"},
		{"url no password", "postgresql://u@db1/app", "postgresql://u@db1/app"},
		{"url host port only", "postgresql://db1:5432/app", "postgresql://db1:5432/app"},
		{"url password in fragment", "postgresql://db1/app#?password=secret", "postgresql://db1/app#?password=secret"},
		{"url both", "postgresql://u:a@db1/app?password=b", "postgresql://u:xxxxx@db1/app?password=xxxxx"},
		{"etcd", "etcd://user:pw@etcd1:2379/service/batman", "etcd://user:xxxxx@etcd1:2379/service/batman"},
		{"http exporter", "https://scrape:pw@exporter:9187/metrics", "https://scrape:xxxxx@exporter:9187/metrics"},
		{"kv quoted", "host=db1 user=pgwatch password='s3 cret' dbname=app", "host=db1 user=pgwatch password=xxxxx dbname=app"},
		{"kv escaped quote", `host=db1 password='it\'s a "secret"' dbname=app`, "host=db1 password=xxxxx dbname=app"},
		{"kv unquoted", "host=db1 password=secret", "host=db1 password=xxxxx"},
		{"kv spaces around equals", "host=db1 password = secret dbname=app", "host=db1 password = xxxxx dbname=app"},
		{"kv sslpassword", "host=db1 sslpassword=secret", "host=db1 sslpassword=xxxxx"},
		{"kv no password", "host=db1 user=pgwatch dbname=app", "host=db1 user=pgwatch dbname=app"},
		{"kv empty password", "host=db1 password=''", "host=db1 password=''"},
		{"kv empty unquoted", "host=db1 password=", "host=db1 password="},
		{"kv unrelated key", "host=db1 mypassword=secret", "host=db1 mypassword=secret"},
		{"empty", "", ""},
		{"not a connection string", "not a connection string at all", ph},
		{"unterminated quote", "host=db1 password='secret", ph},
		{"trailing backslash", `host=db1 password=secret\`, ph},
		{"bad escape in url key", "postgresql://db1/app?pass%zzword=secret", ph},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sources.RedactConnStr(tt.in)
			assert.Equal(t, tt.want, got)
			if tt.want != tt.in && tt.want != ph {
				assert.NotContains(t, got, "secret")
			}
		})
	}
}

func TestRedactConnStrAgreesWithPgx(t *testing.T) {
	for _, s := range []string{
		"postgresql://pgwatch:secret@db1:5432/app?sslmode=require",
		"postgresql://db1/app?user=pgwatch&password=secret",
		"postgresql://db1/app?pass%77ord=secret",
		"postgresql://u:p%40ss@h1:5432,h2:5433/app",
		"host=db1 user=pgwatch password='s3 cret' dbname=app",
		`host=db1 password='it\'s' dbname=app`,
		`host=db1 password=a\ b dbname=app`,
		"host=db1 password = secret",
	} {
		cfg, err := pgconn.ParseConfig(s)
		require.NoError(t, err, s)
		require.NotEmpty(t, cfg.Password, s)
		red, err := pgconn.ParseConfig(sources.RedactConnStr(s))
		require.NoError(t, err, s)
		assert.Equal(t, ph, red.Password, s)
		assert.Equal(t, cfg.Host, red.Host, s)
		assert.Equal(t, cfg.Database, red.Database, s)
	}
}

func TestResolveConnStr(t *testing.T) {
	const stored = "postgresql://pgwatch:secret@db1:5432/app?sslmode=require"
	tests := []struct {
		name, submitted, stored, want string
		err                           error
	}{
		{"placeholder kept", "postgresql://pgwatch:xxxxx@db1:5432/app?sslmode=require", stored, stored, nil},
		{"new password", "postgresql://pgwatch:new@db1:5432/app?sslmode=require", stored, "postgresql://pgwatch:new@db1:5432/app?sslmode=require", nil},
		{"password removed", "postgresql://pgwatch@db1:5432/app?sslmode=require", stored, "postgresql://pgwatch@db1:5432/app?sslmode=require", nil},
		{"other host", "postgresql://pgwatch:xxxxx@other:5432/app?sslmode=require", stored, "", sources.ErrPasswordChanged},
		{"other user", "postgresql://root:xxxxx@db1:5432/app?sslmode=require", stored, "", sources.ErrPasswordChanged},
		{"other parameter", "postgresql://pgwatch:xxxxx@db1:5432/app?sslmode=disable", stored, "", sources.ErrPasswordChanged},
		{"placeholder alone", ph, stored, stored, nil},
		{"placeholder alone, nothing stored", ph, "", "", sources.ErrNoStoredPassword},
		{"placeholder, no stored password", "postgresql://pgwatch:xxxxx@db1/app", "postgresql://pgwatch@db1/app", "", sources.ErrNoStoredPassword},
		{"placeholder, nothing stored", "postgresql://pgwatch:xxxxx@db1/app", "", "", sources.ErrNoStoredPassword},
		{"placeholder, stored unparsable", "postgresql://pgwatch:xxxxx@db1/app", "garbage", "", sources.ErrNoStoredPassword},
		{"placeholder alone, stored unparsable", ph, "garbage", "garbage", nil},
		{"no placeholder, nothing stored", "postgresql://u:pw@db1/app", "", "postgresql://u:pw@db1/app", nil},
		{"unparsable submitted", "garbage", stored, "garbage", nil},
		{"kv quoted kept", "host=db1 password=xxxxx dbname=app", "host=db1 password='s3 cret' dbname=app", "host=db1 password='s3 cret' dbname=app", nil},
		{"kv other host", "host=other password=xxxxx dbname=app", "host=db1 password='s3 cret' dbname=app", "", sources.ErrPasswordChanged},
		{"kv password added elsewhere", "host=db1 password=xxxxx sslpassword=new", "host=db1 password=a", "", sources.ErrPasswordChanged},
		{"two positions, one new", "postgresql://u:xxxxx@db1/app?sslpassword=new", "postgresql://u:pw@db1/app?sslpassword=old", "postgresql://u:pw@db1/app?sslpassword=new", nil},
		{"two positions, both kept", "postgresql://u:xxxxx@db1/app?password=xxxxx", "postgresql://u:a@db1/app?password=b", "postgresql://u:a@db1/app?password=b", nil},
		{"form changed", "host=db1 password=xxxxx", stored, "", sources.ErrNoStoredPassword},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := sources.ResolveConnStr(tt.submitted, tt.stored)
			if tt.err != nil {
				assert.ErrorIs(t, err, tt.err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestResolveRoundTrip(t *testing.T) {
	pieces := []string{"postgresql://", "u", ":", "@", "pw", "h1", ",", "/", "?", "&", "=", "#", "%40", "%77",
		"password", "sslpassword", "host", " ", "'", `\`, "xxxxx", "a b", "://", "etcd"}
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		var b strings.Builder
		for range rnd.IntN(12) {
			b.WriteString(pieces[rnd.IntN(len(pieces))])
		}
		s := b.String()
		got, err := sources.ResolveConnStr(sources.RedactConnStr(s), s)
		if s == "" {
			assert.NoError(t, err)
			assert.Empty(t, got)
			continue
		}
		require.NoError(t, err, "%q", s)
		require.Equal(t, s, got, "%q", s)
	}
}
