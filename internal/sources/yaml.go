package sources

// This file contains the implementation of the ReaderWriter interface for the YAML file.

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

func NewYAMLSourcesReaderWriter(ctx context.Context, path string) (ReaderWriter, error) {
	return &fileSourcesReaderWriter{
		ctx:  ctx,
		path: path,
	}, nil
}

var ErrEnvVarRef = errors.New("values starting with $ can only be set in the sources file")

type fileSourcesReaderWriter struct {
	ctx  context.Context
	path string
	sync.Mutex
}

// WriteSources writes sources to file with locking
func (fcr *fileSourcesReaderWriter) WriteSources(mds Sources) error {
	fcr.Lock()
	defer fcr.Unlock()
	return fcr.writeSources(mds)
}

// writeSources writes sources to file without locking (internal use only)
func (fcr *fileSourcesReaderWriter) writeSources(mds Sources) error {
	yamlData, _ := yaml.Marshal(mds)
	return os.WriteFile(fcr.path, yamlData, 0644)
}

// UpdateSource updates an existing source or creates it if it doesn't exist, then writes the updated sources back to file
func (fcr *fileSourcesReaderWriter) UpdateSource(md Source) error {
	fcr.Lock()
	defer fcr.Unlock()
	dbs, err := fcr.getSources(false)
	if err != nil {
		return err
	}
	for i, db := range dbs {
		if fcr.expandEnvVars(db).Name == md.Name {
			if dbs[i], err = keepEnvRefs(db, md); err != nil {
				return err
			}
			return fcr.writeSources(dbs)
		}
	}
	if md, err = keepEnvRefs(connStrRef(dbs, md.ConnStr), md); err != nil {
		return err
	}
	dbs = append(dbs, md)
	return fcr.writeSources(dbs)
}

// CreateSource creates a new source if it doesn't already exist, then writes the updated sources back to file
func (fcr *fileSourcesReaderWriter) CreateSource(md Source) error {
	fcr.Lock()
	defer fcr.Unlock()
	dbs, err := fcr.getSources(false)
	if err != nil {
		return err
	}
	// Check if source already exists
	for _, db := range dbs {
		if fcr.expandEnvVars(db).Name == md.Name {
			return ErrSourceExists
		}
	}
	if md, err = keepEnvRefs(connStrRef(dbs, md.ConnStr), md); err != nil {
		return err
	}
	dbs = append(dbs, md)
	return fcr.writeSources(dbs)
}

// DeleteSource deletes a source by name and writes the updated sources back to file
func (fcr *fileSourcesReaderWriter) DeleteSource(name string) error {
	fcr.Lock()
	defer fcr.Unlock()
	dbs, err := fcr.getSources(false)
	if err != nil {
		return err
	}
	dbs = slices.DeleteFunc(dbs, func(md Source) bool { return fcr.expandEnvVars(md).Name == name })
	return fcr.writeSources(dbs)
}

// GetSources reads sources from file with locking
func (fcr *fileSourcesReaderWriter) GetSources() (dbs Sources, err error) {
	fcr.Lock()
	defer fcr.Unlock()
	return fcr.getSources(true)
}

// getSources reads sources from file without locking (internal use only);
// writers pass expand=false to keep env var references in the file
func (fcr *fileSourcesReaderWriter) getSources(expand bool) (dbs Sources, err error) {
	var fi fs.FileInfo
	if fi, err = os.Stat(fcr.path); err != nil {
		return
	}
	switch mode := fi.Mode(); {
	case mode.IsDir():
		var entries []os.DirEntry
		if entries, err = os.ReadDir(fcr.path); err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if ext := strings.ToLower(filepath.Ext(entry.Name())); ext != ".yaml" && ext != ".yml" {
				continue
			}
			var mdbs Sources
			if mdbs, err = fcr.loadSourcesFromFile(filepath.Join(fcr.path, entry.Name()), expand); err != nil {
				return
			}
			dbs = append(dbs, mdbs...)
		}
	case mode.IsRegular():
		dbs, err = fcr.loadSourcesFromFile(fcr.path, expand)
	}
	if err != nil {
		return nil, err
	}
	if !expand { // names must be unique after expansion
		expanded := slices.Clone(dbs)
		for i := range expanded {
			expanded[i] = fcr.expandEnvVars(expanded[i])
		}
		_, err = expanded.Validate()
		return dbs, err
	}
	return dbs.Validate()
}

// loadSourcesFromFile reads sources from a single YAML file, optionally expands environment variables, and returns them
func (fcr *fileSourcesReaderWriter) loadSourcesFromFile(configFilePath string, expand bool) (dbs Sources, err error) {
	var yamlFile []byte
	if yamlFile, err = os.ReadFile(configFilePath); err != nil {
		return
	}
	c := make(Sources, 0) // there can be multiple configs in a single file
	if err = yaml.Unmarshal(yamlFile, &c); err != nil {
		return
	}
	for _, v := range c {
		if expand {
			v = fcr.expandEnvVars(v)
		}
		dbs = append(dbs, v)
	}
	return
}

// envRefFields lists the fields subject to env var expansion
func envRefFields(md *Source) []*string {
	return []*string{&md.ConnStr, &md.Group, (*string)(&md.Kind), &md.Name, &md.IncludePattern,
		&md.ExcludePattern, &md.PresetMetrics, &md.PresetMetricsStandby}
}

var lineBreaks = strings.NewReplacer("\r", "", "\n", "")

// expandsTo ignores line breaks, the web UI's text inputs strip them
func expandsTo(ref, value string) bool {
	return strings.HasPrefix(ref, "$") && lineBreaks.Replace(os.ExpandEnv(ref)) == lineBreaks.Replace(value)
}

// connStrRef finds the stored reference behind connStr, so copies of a source don't persist its secret
func connStrRef(dbs Sources, connStr string) Source {
	for _, db := range dbs {
		if connStr != "" && expandsTo(db.ConnStr, connStr) {
			return Source{ConnStr: db.ConnStr}
		}
	}
	return Source{}
}

// keepEnvRefs restores the env var references of the stored source in md and rejects new ones
func keepEnvRefs(stored, md Source) (Source, error) {
	refs := envRefFields(&stored)
	for i, f := range envRefFields(&md) {
		ref := *refs[i]
		switch {
		case expandsTo(ref, *f):
			*f = ref
		case strings.HasPrefix(*f, "$") && *f != ref:
			return md, ErrEnvVarRef
		}
	}
	return md, nil
}

func (fcr *fileSourcesReaderWriter) expandEnvVars(md Source) Source {
	for _, f := range envRefFields(&md) {
		if strings.HasPrefix(*f, "$") {
			*f = os.ExpandEnv(*f)
		}
	}
	return md
}
