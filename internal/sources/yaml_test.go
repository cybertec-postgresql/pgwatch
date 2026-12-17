package sources_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybertec-postgresql/pgwatch/v6/internal/sources"
	"github.com/stretchr/testify/assert"
)

// the number of entries in the sample.sources.yaml file
const sampleEntriesNumber = 5

const (
	contribDir = "../../contrib/"
	sampleFile = "../../contrib/sample.sources.yaml"
)

func TestNewYAMLSourcesReaderWriter(t *testing.T) {
	a := assert.New(t)
	yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, sampleFile)
	a.NoError(err)
	a.NotNil(t, yamlrw)
}

func TestYAMLGetMonitoredDatabases(t *testing.T) {
	a := assert.New(t)

	t.Run("single file", func(*testing.T) {
		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, sampleFile)
		a.NoError(err)

		dbs, err := yamlrw.GetSources()
		a.NoError(err)
		a.Len(dbs, sampleEntriesNumber)
	})

	t.Run("nonexistent file", func(*testing.T) {
		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, "nonexistent.yaml")
		a.NoError(err)
		dbs, err := yamlrw.GetSources()
		a.Error(err)
		a.Nil(dbs)
	})

	t.Run("garbage file", func(*testing.T) {
		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, filepath.Join(contribDir, "yaml.go"))
		a.NoError(err)
		dbs, err := yamlrw.GetSources()
		a.Error(err)
		a.Nil(dbs)
	})

	t.Run("duplicate in single file", func(t *testing.T) {
		tmpFile := filepath.Join(t.TempDir(), "duplicate.yaml")
		yamlContent := `
- name: test1
  conn_str: postgresql://localhost/test1
- name: test2
  conn_str: postgresql://localhost/test2
- name: test1
  conn_str: postgresql://localhost/test1_duplicate
`
		err := os.WriteFile(tmpFile, []byte(yamlContent), 0644)
		a.NoError(err)
		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpFile)
		a.NoError(err)

		dbs, err := yamlrw.GetSources()
		a.Error(err)
		a.Nil(dbs)
	})

	t.Run("duplicates across files", func(t *testing.T) {
		tmpDir := t.TempDir()
		yamlContent1 := `
- name: test1
  conn_str: postgresql://localhost/test1
- name: test2
  conn_str: postgresql://localhost/test2
`
		err := os.WriteFile(filepath.Join(tmpDir, "sources1.yaml"), []byte(yamlContent1), 0644)
		a.NoError(err)

		yamlContent2 := `
- name: test1
  conn_str: postgresql://localhost/test1_duplicate
`
		err = os.WriteFile(filepath.Join(tmpDir, "sources2.yaml"), []byte(yamlContent2), 0644)
		a.NoError(err)
		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpDir)
		a.NoError(err)

		dbs, err := yamlrw.GetSources()
		a.Error(err)
		a.Nil(dbs)
	})

	t.Run("directory with yaml and yml files", func(t *testing.T) {
		tmpDir := t.TempDir()
		yamlContent1 := `
- name: dir_test1
  conn_str: postgresql://localhost/test1
`
		yamlContent2 := `
- name: dir_test2
  conn_str: postgresql://localhost/test2
`
		err := os.WriteFile(filepath.Join(tmpDir, "sources.yaml"), []byte(yamlContent1), 0644)
		a.NoError(err)
		err = os.WriteFile(filepath.Join(tmpDir, "sources.yml"), []byte(yamlContent2), 0644)
		a.NoError(err)
		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpDir)
		a.NoError(err)
		dbs, err := yamlrw.GetSources()
		a.NoError(err)
		a.Len(dbs, 2)
	})
}

func TestYAMLDeleteDatabase(t *testing.T) {
	a := assert.New(t)

	t.Run("happy path", func(*testing.T) {
		data, err := os.ReadFile(sampleFile)
		a.NoError(err)
		tmpSampleFile := filepath.Join(t.TempDir(), "sample.sources.yaml")
		err = os.WriteFile(tmpSampleFile, data, 0644)
		a.NoError(err)
		defer os.Remove(tmpSampleFile)

		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpSampleFile)
		a.NoError(err)

		err = yamlrw.DeleteSource("test1")
		a.NoError(err)

		dbs, err := yamlrw.GetSources()
		a.NoError(err)
		a.Len(dbs, sampleEntriesNumber-1)
	})

	t.Run("nonexistent file", func(*testing.T) {
		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, "nonexistent.yaml")
		a.NoError(err)
		err = yamlrw.DeleteSource("test1")
		a.Error(err)
	})
}

func TestYAMLUpdateDatabase(t *testing.T) {
	a := assert.New(t)

	t.Run("happy path", func(*testing.T) {
		data, err := os.ReadFile(sampleFile)
		a.NoError(err)
		tmpSampleFile := filepath.Join(t.TempDir(), "sample.sources.yaml")
		err = os.WriteFile(tmpSampleFile, data, 0644)
		a.NoError(err)
		defer os.Remove(tmpSampleFile)

		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpSampleFile)
		a.NoError(err)

		// change the connection string of the first database
		md := sources.Source{}
		md.Name = "test1"
		md.ConnStr = "postgresql://localhost/test1"
		err = yamlrw.UpdateSource(md)
		a.NoError(err)

		// add a new database
		md = sources.Source{}
		md.Name = "test5"
		md.ConnStr = "postgresql://localhost/test5"
		err = yamlrw.UpdateSource(md)
		a.NoError(err)

		dbs, err := yamlrw.GetSources()
		a.NoError(err)
		a.Len(dbs, sampleEntriesNumber+1)
		dbs[0].ConnStr = "postgresql://localhost/test1"
		dbs[sampleEntriesNumber].ConnStr = "postgresql://localhost/test5"
	})

	t.Run("nonexistent file", func(*testing.T) {
		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, "")
		a.NoError(err)
		err = yamlrw.UpdateSource(sources.Source{})
		a.Error(err)
	})
}

func TestYAMLCreateSource(t *testing.T) {
	a := assert.New(t)

	t.Run("happy_path", func(*testing.T) {
		data, err := os.ReadFile(sampleFile)
		a.NoError(err)
		tmpSampleFile := filepath.Join(t.TempDir(), "sample.sources.yaml")
		err = os.WriteFile(tmpSampleFile, data, 0644)
		a.NoError(err)
		defer os.Remove(tmpSampleFile)

		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpSampleFile)
		a.NoError(err)

		// Create a new source
		md := sources.Source{
			Name:    "new_source",
			ConnStr: "postgresql://localhost/new_db",
			Kind:    sources.SourcePostgres,
		}
		err = yamlrw.CreateSource(md)
		a.NoError(err)

		// Verify it was created
		dbs, err := yamlrw.GetSources()
		a.NoError(err)
		a.Len(dbs, sampleEntriesNumber+1)

		// Try to create the same source again - should fail
		err = yamlrw.CreateSource(md)
		a.Error(err)
		a.ErrorIs(sources.ErrSourceExists, err)
	})

	t.Run("duplicate_source", func(*testing.T) {
		data, err := os.ReadFile(sampleFile)
		a.NoError(err)
		tmpSampleFile := filepath.Join(t.TempDir(), "sample.sources.yaml")
		err = os.WriteFile(tmpSampleFile, data, 0644)
		a.NoError(err)
		defer os.Remove(tmpSampleFile)

		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpSampleFile)
		a.NoError(err)

		// Try to create a source that already exists
		md := sources.Source{
			Name:    "test1", // This name already exists in sample file
			ConnStr: "postgresql://localhost/test1",
			Kind:    sources.SourcePostgres,
		}
		err = yamlrw.CreateSource(md)
		a.Error(err)
		a.ErrorIs(sources.ErrSourceExists, err)
	})
}

func TestExpandEnvVars(t *testing.T) {
	a := assert.New(t)

	// Set environment variables for testing
	t.Setenv("PGW_TEST_NAME", "expanded_name")
	t.Setenv("PGW_TEST_GROUP", "expanded_group")
	t.Setenv("PGW_TEST_CONNSTR", "postgresql://localhost/expanded")
	t.Setenv("PGW_TEST_KIND", "postgres")
	t.Setenv("PGW_TEST_INCLUDE", "include_pattern")
	t.Setenv("PGW_TEST_EXCLUDE", "exclude_pattern")
	t.Setenv("PGW_TEST_PRESET", "exhaustive")
	t.Setenv("PGW_TEST_PRESET_STANDBY", "standby_preset")

	t.Run("all fields expanded", func(*testing.T) {
		tmpFile := filepath.Join(t.TempDir(), "env_sources.yaml")
		yamlContent := `
- name: $PGW_TEST_NAME
  group: $PGW_TEST_GROUP
  conn_str: $PGW_TEST_CONNSTR
  kind: $PGW_TEST_KIND
  include_pattern: $PGW_TEST_INCLUDE
  exclude_pattern: $PGW_TEST_EXCLUDE
  preset_metrics: $PGW_TEST_PRESET
  preset_metrics_standby: $PGW_TEST_PRESET_STANDBY
`
		err := os.WriteFile(tmpFile, []byte(yamlContent), 0644)
		a.NoError(err)

		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpFile)
		a.NoError(err)

		dbs, err := yamlrw.GetSources()
		a.NoError(err)
		a.Len(dbs, 1)

		src := dbs[0]
		a.Equal("expanded_name", src.Name)
		a.Equal("expanded_group", src.Group)
		a.Equal("postgresql://localhost/expanded", src.ConnStr)
		a.Equal(sources.SourcePostgres, src.Kind)
		a.Equal("include_pattern", src.IncludePattern)
		a.Equal("exclude_pattern", src.ExcludePattern)
		a.Equal("exhaustive", src.PresetMetrics)
		a.Equal("standby_preset", src.PresetMetricsStandby)
	})

	t.Run("no expansion without dollar prefix", func(*testing.T) {
		tmpFile := filepath.Join(t.TempDir(), "no_env_sources.yaml")
		yamlContent := `
- name: literal_name
  group: literal_group
  conn_str: postgresql://localhost/literal
  kind: postgres
  include_pattern: literal_include
  exclude_pattern: literal_exclude
  preset_metrics: basic
  preset_metrics_standby: basic_standby
`
		err := os.WriteFile(tmpFile, []byte(yamlContent), 0644)
		a.NoError(err)

		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpFile)
		a.NoError(err)

		dbs, err := yamlrw.GetSources()
		a.NoError(err)
		a.Len(dbs, 1)

		src := dbs[0]
		a.Equal("literal_name", src.Name)
		a.Equal("literal_group", src.Group)
		a.Equal("postgresql://localhost/literal", src.ConnStr)
		a.Equal(sources.SourcePostgres, src.Kind)
		a.Equal("literal_include", src.IncludePattern)
		a.Equal("literal_exclude", src.ExcludePattern)
		a.Equal("basic", src.PresetMetrics)
		a.Equal("basic_standby", src.PresetMetricsStandby)
	})

	t.Run("unset env var expands to empty", func(*testing.T) {
		tmpFile := filepath.Join(t.TempDir(), "unset_env_sources.yaml")
		yamlContent := `
- name: $PGW_UNSET_VAR
  conn_str: postgresql://localhost/test
`
		err := os.WriteFile(tmpFile, []byte(yamlContent), 0644)
		a.NoError(err)

		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpFile)
		a.NoError(err)

		dbs, err := yamlrw.GetSources()
		a.NoError(err)
		a.Len(dbs, 1)
		a.Equal("", dbs[0].Name)
	})
}

func TestConcurrentSourceUpdates(t *testing.T) {
	a := assert.New(t)
	tempDir := t.TempDir()
	tempFile := filepath.Join(tempDir, "sources.yaml")

	yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tempFile)
	a.NoError(err)

	err = yamlrw.WriteSources(sources.Sources{})
	a.NoError(err)

	numGoroutines := 10
	var wg sync.WaitGroup

	// Each goroutine will add a unique source
	for id := range numGoroutines {
		wg.Go(func() {
			testSource := sources.Source{
				Name:          fmt.Sprintf("source_%d", id),
				ConnStr:       fmt.Sprintf("postgresql://localhost/test_%d", id),
				Kind:          sources.SourcePostgres,
				PresetMetrics: "basic",
			}
			time.Sleep(time.Millisecond * time.Duration(id%3))
			err := yamlrw.UpdateSource(testSource)
			a.NoError(err, "Error during concurrent update")
		})
	}

	wg.Wait()

	finalSources, err := yamlrw.GetSources()
	a.NoError(err)
	a.Equal(numGoroutines, len(finalSources), "Some updates were lost due to race condition!")
}

func TestGetSourcesDirWithInvalidYAML(t *testing.T) {
	dir := t.TempDir()
	err := os.WriteFile(filepath.Join(dir, "bad.yaml"), []byte("invalid: yaml: {unclosed"), 0644)
	assert.NoError(t, err)
	yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, dir)
	assert.NoError(t, err)
	_, err = yamlrw.GetSources()
	assert.Error(t, err)
}

func TestCreateSourceGetSourcesError(t *testing.T) {
	nonExistent := filepath.Join(t.TempDir(), "does_not_exist", "sources.yaml")
	yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, nonExistent)
	assert.NoError(t, err)
	assert.Error(t, yamlrw.CreateSource(sources.Source{Name: "x"}))
}

// TestMutationsWriteError verifies that UpdateSource, DeleteSource, and CreateSource
// propagate write errors when the path is a directory (cannot be overwritten as a file).
func TestMutationsWriteError(t *testing.T) {
	// Using a dir as the file path: getSources succeeds (reads empty dir),
	// but writeSources fails because os.WriteFile cannot write to a directory.
	dir := t.TempDir()
	yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, dir)
	assert.NoError(t, err)

	assert.Error(t, yamlrw.UpdateSource(sources.Source{Name: "x"}))
	assert.Error(t, yamlrw.DeleteSource("x"))
	assert.Error(t, yamlrw.CreateSource(sources.Source{Name: "x"}))
}

// T048: full REQ-033 YAML example (two prometheus sources, one with TLS URL + custom_tags,
// one in scrape-all mode) must unmarshal and pass Validate() without error.
func TestYAML_PrometheusREQ033Example(t *testing.T) {
	a := assert.New(t)
	tmpFile := filepath.Join(t.TempDir(), "req033.sources.yaml")
	yamlContent := `
- name: postgres-exporter-prod
  kind: prometheus
  conn_str: "https://user:secret@localhost:9187/metrics?tlsrootcert=/etc/ssl/certs/my-ca.pem"
  is_enabled: true
  custom_metrics:
    pg_stat_activity_count: 30
    pg_stat_bgwriter_checkpoints_timed: 60
  custom_tags:
    env: production

- name: node-exporter-prod
  kind: prometheus
  conn_str: "http://localhost:9100/metrics"
  is_enabled: true
`
	err := os.WriteFile(tmpFile, []byte(yamlContent), 0644)
	a.NoError(err)

	yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpFile)
	a.NoError(err)

	srcs, err := yamlrw.GetSources()
	a.NoError(err)

	srcs, err = srcs.Validate()
	a.NoError(err)
	if !a.Len(srcs, 2) {
		return
	}

	prod := srcs[0]
	a.Equal(sources.SourcePrometheus, prod.Kind)
	a.Equal("postgres-exporter-prod", prod.Name)
	a.Equal("https://user:secret@localhost:9187/metrics?tlsrootcert=/etc/ssl/certs/my-ca.pem", prod.ConnStr)
	a.Equal("production", prod.CustomTags["env"])
	a.Equal(30, prod.Metrics["pg_stat_activity_count"])
	a.Equal(60, prod.Metrics["pg_stat_bgwriter_checkpoints_timed"])

	scrapeAll := srcs[1]
	a.Equal(sources.SourcePrometheus, scrapeAll.Kind)
	a.Equal("node-exporter-prod", scrapeAll.Name)
	a.Empty(scrapeAll.Metrics)
}

func TestYAML_PrometheusSourceRoundTrip(t *testing.T) {
	a := assert.New(t)
	tmpFile := filepath.Join(t.TempDir(), "prometheus.sources.yaml")
	yamlContent := `
- name: my-postgres-exporter
  kind: prometheus
  conn_str: "http://localhost:9187/metrics"
  custom_metrics:
    pg_stat_activity_count: 30
  custom_tags:
    env: production
  is_enabled: true
`

	err := os.WriteFile(tmpFile, []byte(yamlContent), 0644)
	a.NoError(err)

	yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpFile)
	a.NoError(err)

	srcs, err := yamlrw.GetSources()
	a.NoError(err)

	srcs, err = srcs.Validate()
	a.NoError(err)
	if !a.Len(srcs, 1) {
		return
	}

	src := srcs[0]
	a.Equal(sources.SourcePrometheus, src.Kind)
	a.Equal("http://localhost:9187/metrics", src.ConnStr)
	a.Contains(src.Metrics, "pg_stat_activity_count")
	a.Equal(30, src.Metrics["pg_stat_activity_count"])
	a.Equal("production", src.CustomTags["env"])
}

func TestYAMLEnvRefsAndWrites(t *testing.T) {
	const yamlContent = `
- name: $PGW_TEST_NAME
  group: $PGW_TEST_GROUP
  conn_str: $PGW_TEST_CONNSTR
- name: plain
  conn_str: postgresql://localhost/plain
`
	t.Setenv("PGW_TEST_NAME", "expanded_name")
	t.Setenv("PGW_TEST_GROUP", "expanded_group")
	t.Setenv("PGW_TEST_CONNSTR", "postgresql://user:secret@localhost/expanded")
	t.Setenv("PGW_TEST_SECRET", "secret")

	setup := func(t *testing.T) (sources.ReaderWriter, func() string) {
		tmpFile := filepath.Join(t.TempDir(), "sources.yaml")
		assert.NoError(t, os.WriteFile(tmpFile, []byte(yamlContent), 0644))
		yamlrw, err := sources.NewYAMLSourcesReaderWriter(ctx, tmpFile)
		assert.NoError(t, err)
		return yamlrw, func() string {
			data, err := os.ReadFile(tmpFile)
			assert.NoError(t, err)
			return string(data)
		}
	}

	t.Run("writes keep references of untouched sources", func(t *testing.T) {
		yamlrw, content := setup(t)
		assert.NoError(t, yamlrw.CreateSource(sources.Source{Name: "new", ConnStr: "postgresql://localhost/new"}))
		assert.NoError(t, yamlrw.UpdateSource(sources.Source{Name: "plain", ConnStr: "postgresql://localhost/changed"}))
		assert.NoError(t, yamlrw.DeleteSource("new"))
		assert.Contains(t, content(), "name: $PGW_TEST_NAME")
		assert.Contains(t, content(), "group: $PGW_TEST_GROUP")
		assert.Contains(t, content(), "conn_str: $PGW_TEST_CONNSTR")
		assert.NotContains(t, content(), "secret")
	})

	t.Run("update keeps references of unchanged fields", func(t *testing.T) {
		yamlrw, content := setup(t)
		dbs, err := yamlrw.GetSources()
		assert.NoError(t, err)
		md := dbs[0] // as REST returns it: expanded
		md.Group = "changed_group"
		assert.NoError(t, yamlrw.UpdateSource(md))
		assert.Contains(t, content(), "name: $PGW_TEST_NAME")
		assert.Contains(t, content(), "group: changed_group")
		assert.Contains(t, content(), "conn_str: $PGW_TEST_CONNSTR")
		assert.NotContains(t, content(), "secret")

		dbs, err = yamlrw.GetSources()
		assert.NoError(t, err)
		assert.Len(t, dbs, 2)
		assert.Equal(t, "changed_group", dbs[0].Group)
		assert.Equal(t, "postgresql://user:secret@localhost/expanded", dbs[0].ConnStr)
	})

	t.Run("delete by expanded name", func(t *testing.T) {
		yamlrw, content := setup(t)
		assert.NoError(t, yamlrw.DeleteSource("expanded_name"))
		assert.NotContains(t, content(), "PGW_TEST")
	})

	t.Run("create with existing expanded name", func(t *testing.T) {
		yamlrw, _ := setup(t)
		assert.ErrorIs(t, yamlrw.CreateSource(sources.Source{Name: "expanded_name"}), sources.ErrSourceExists)
	})

	t.Run("copies reuse the conn_str reference", func(t *testing.T) {
		yamlrw, content := setup(t)
		dbs, err := yamlrw.GetSources()
		assert.NoError(t, err)
		md := dbs[0]
		md.Name = "copy"
		assert.NoError(t, yamlrw.CreateSource(md))
		md.Name = "upserted"
		assert.NoError(t, yamlrw.UpdateSource(md))
		assert.Equal(t, 3, strings.Count(content(), "conn_str: $PGW_TEST_CONNSTR"))
		assert.NotContains(t, content(), "secret")
	})

	t.Run("line breaks stripped by the client keep the reference", func(t *testing.T) {
		t.Setenv("PGW_TEST_CONNSTR", "postgresql://user:secret@localhost/expanded\r\n")
		yamlrw, content := setup(t)
		md := sources.Source{Name: "expanded_name", ConnStr: "postgresql://user:secret@localhost/expanded"}
		assert.NoError(t, yamlrw.UpdateSource(md))
		md.Name = "copy"
		assert.NoError(t, yamlrw.CreateSource(md))
		assert.Equal(t, 2, strings.Count(content(), "conn_str: $PGW_TEST_CONNSTR"))
		assert.NotContains(t, content(), "secret")
	})

	t.Run("writes refuse names duplicated after expansion", func(t *testing.T) {
		t.Setenv("PGW_TEST_NAME", "plain")
		yamlrw, content := setup(t)
		assert.ErrorContains(t, yamlrw.CreateSource(sources.Source{Name: "new"}), "duplicate")
		assert.ErrorContains(t, yamlrw.UpdateSource(sources.Source{Name: "plain"}), "duplicate")
		assert.ErrorContains(t, yamlrw.DeleteSource("plain"), "duplicate")
		assert.YAMLEq(t, yamlContent, content())
	})

	t.Run("new references are rejected", func(t *testing.T) {
		yamlrw, content := setup(t)
		for _, md := range []sources.Source{
			{Name: "new", Group: "$PGW_TEST_SECRET"},
			{Name: "new", ConnStr: "${PGW_UNSET_VAR}postgresql://attacker/x?password=${PGW_TEST_SECRET}"},
			{Name: "$PGW_TEST_SECRET"},
			{Name: "new", Kind: "$PGW_TEST_SECRET"},
			{Name: "new", IncludePattern: "$PGW_TEST_SECRET"},
			{Name: "new", ExcludePattern: "$PGW_TEST_SECRET"},
			{Name: "new", PresetMetrics: "$PGW_TEST_SECRET"},
			{Name: "new", PresetMetricsStandby: "$PGW_TEST_SECRET"},
		} {
			assert.ErrorIs(t, yamlrw.CreateSource(md), sources.ErrEnvVarRef)
			assert.ErrorIs(t, yamlrw.UpdateSource(md), sources.ErrEnvVarRef)
		}
		// existing sources, the second one borrowing another field's reference
		assert.ErrorIs(t, yamlrw.UpdateSource(sources.Source{Name: "plain", Group: "$PGW_TEST_CONNSTR"}), sources.ErrEnvVarRef)
		assert.ErrorIs(t, yamlrw.UpdateSource(sources.Source{Name: "expanded_name", Group: "$PGW_TEST_CONNSTR"}), sources.ErrEnvVarRef)
		assert.YAMLEq(t, yamlContent, content())
	})
}
