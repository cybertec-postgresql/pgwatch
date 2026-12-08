package webserver

import (
	"fmt"
	"io"
	"net/http"

	jsoniter "github.com/json-iterator/go"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
)

func (s *WebUIServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// return stored metrics
		res, err := s.GetMetrics()
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		_, _ = w.Write([]byte(res))

	case http.MethodPost:
		// add new stored metric (REST-compliant: POST for creation only)
		params, err := io.ReadAll(r.Body)
		if err != nil {
			s.writeError(w, r, fmt.Errorf("%w: %w", errInvalidBody, err))
			return
		}
		// For collection endpoint POST, extract name from request body
		// The individual endpoint PUT /metric/{name} should be used for updates
		if err = s.CreateMetric(params); err != nil {
			s.writeError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusCreated)

	case http.MethodOptions:
		w.Header().Set("Allow", "GET, POST, OPTIONS")
		w.WriteHeader(http.StatusOK)

	default:
		w.Header().Set("Allow", "GET, POST, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// GetMetrics returns the list of metrics
func (s *WebUIServer) GetMetrics() (res string, err error) {
	var mr *metrics.Metrics
	if mr, err = s.metricsReaderWriter.GetMetrics(); err != nil {
		return
	}
	b, _ := jsoniter.ConfigFastest.Marshal(mr.MetricDefs)
	res = string(b)
	return
}

// UpdateMetric updates the stored metric information
func (s *WebUIServer) UpdateMetric(name string, params []byte) error {
	var m metrics.Metric
	if err := jsoniter.ConfigFastest.Unmarshal(params, &m); err != nil {
		return fmt.Errorf("%w: %w", errInvalidJSON, err)
	}
	return s.metricsReaderWriter.UpdateMetric(name, m)
}

// CreateMetric creates new metrics (for REST collection endpoint)
// Supports both single and bulk creation from a map of metric names to metric definitions
func (s *WebUIServer) CreateMetric(params []byte) error {
	// For collection endpoint, we expect the JSON to be a map with name as key and metric as value
	var namedMetrics map[string]metrics.Metric
	if err := jsoniter.ConfigFastest.Unmarshal(params, &namedMetrics); err != nil {
		return fmt.Errorf("%w: %w", errInvalidJSON, err)
	}
	if len(namedMetrics) == 0 {
		return metrics.ErrInvalidMetric
	}

	// Create all metrics, returning the first error encountered
	for metricName, metric := range namedMetrics {
		if err := s.metricsReaderWriter.CreateMetric(metricName, metric); err != nil {
			return err
		}
	}
	return nil
}

// DeleteMetric removes the metric from the configuration
func (s *WebUIServer) DeleteMetric(name string) error {
	return s.metricsReaderWriter.DeleteMetric(name)
}

// handleMetricItem handles individual metric operations using REST-compliant HTTP methods
// and path parameters like /metric/{name}
func (s *WebUIServer) handleMetricItem(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		http.Error(w, "metric name is required", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.getMetricByName(w, r, name)
	case http.MethodPut:
		s.updateMetricByName(w, r, name)
	case http.MethodDelete:
		s.deleteMetricByName(w, r, name)
	case http.MethodOptions:
		w.Header().Set("Allow", "GET, PUT, DELETE, OPTIONS")
		w.WriteHeader(http.StatusOK)
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// getMetricByName returns a specific metric by name
func (s *WebUIServer) getMetricByName(w http.ResponseWriter, r *http.Request, name string) {
	mr, err := s.metricsReaderWriter.GetMetrics()
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	if metric, exists := mr.MetricDefs[name]; exists {
		b, _ := jsoniter.ConfigFastest.Marshal(metric)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
		return
	}

	s.writeError(w, r, metrics.ErrMetricNotFound)
}

// updateMetricByName updates an existing metric using PUT semantics
func (s *WebUIServer) updateMetricByName(w http.ResponseWriter, r *http.Request, name string) {
	params, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeError(w, r, fmt.Errorf("%w: %w", errInvalidBody, err))
		return
	}

	if err = s.UpdateMetric(name, params); err != nil {
		s.writeError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// deleteMetricByName deletes a metric by name
func (s *WebUIServer) deleteMetricByName(w http.ResponseWriter, r *http.Request, name string) {
	if err := s.metricsReaderWriter.DeleteMetric(name); err != nil {
		s.writeError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func (s *WebUIServer) handlePresets(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// return stored Presets
		res, err := s.GetPresets()
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		_, _ = w.Write([]byte(res))

	case http.MethodPost:
		// add new stored Preset (REST-compliant: POST for creation only)
		params, err := io.ReadAll(r.Body)
		if err != nil {
			s.writeError(w, r, fmt.Errorf("%w: %w", errInvalidBody, err))
			return
		}
		if err = s.CreatePreset(params); err != nil {
			s.writeError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusCreated)

	case http.MethodOptions:
		w.Header().Set("Allow", "GET, POST, OPTIONS")
		w.WriteHeader(http.StatusOK)

	default:
		w.Header().Set("Allow", "GET, POST, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// UpdatePreset updates the stored preset
func (s *WebUIServer) UpdatePreset(name string, params []byte) error {
	var p metrics.Preset
	if err := jsoniter.ConfigFastest.Unmarshal(params, &p); err != nil {
		return fmt.Errorf("%w: %w", errInvalidJSON, err)
	}
	return s.metricsReaderWriter.UpdatePreset(name, p)
}

// CreatePreset creates new presets (for REST collection endpoint)
// Supports both single and bulk creation
func (s *WebUIServer) CreatePreset(params []byte) error {
	// We expect the JSON to be a map with name as key and preset as value
	var namedPresets map[string]metrics.Preset
	if err := jsoniter.ConfigFastest.Unmarshal(params, &namedPresets); err != nil {
		return fmt.Errorf("%w: %w", errInvalidJSON, err)
	}
	if len(namedPresets) == 0 {
		return metrics.ErrInvalidPreset
	}

	// Create all presets, returning the first error encountered
	for presetName, preset := range namedPresets {
		if err := s.metricsReaderWriter.CreatePreset(presetName, preset); err != nil {
			return err
		}
	}
	return nil
}

// GetPresets returns the list of available presets
func (s *WebUIServer) GetPresets() (res string, err error) {
	var mr *metrics.Metrics
	if mr, err = s.metricsReaderWriter.GetMetrics(); err != nil {
		return
	}
	b, _ := jsoniter.ConfigFastest.Marshal(mr.PresetDefs)
	res = string(b)
	return
}

// DeletePreset removes the preset from the configuration
func (s *WebUIServer) DeletePreset(name string) error {
	return s.metricsReaderWriter.DeletePreset(name)
}

// handlePresetItem handles individual preset operations using REST-compliant HTTP methods
// and path parameters like /preset/{name}
func (s *WebUIServer) handlePresetItem(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		http.Error(w, "preset name is required", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.getPresetByName(w, r, name)
	case http.MethodPut:
		s.updatePresetByName(w, r, name)
	case http.MethodDelete:
		s.deletePresetByName(w, r, name)
	case http.MethodOptions:
		w.Header().Set("Allow", "GET, PUT, DELETE, OPTIONS")
		w.WriteHeader(http.StatusOK)
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// getPresetByName returns a specific preset by name
func (s *WebUIServer) getPresetByName(w http.ResponseWriter, r *http.Request, name string) {
	mr, err := s.metricsReaderWriter.GetMetrics()
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	if preset, exists := mr.PresetDefs[name]; exists {
		b, _ := jsoniter.ConfigFastest.Marshal(preset)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
		return
	}

	s.writeError(w, r, metrics.ErrPresetNotFound)
}

// updatePresetByName updates an existing preset using PUT semantics
func (s *WebUIServer) updatePresetByName(w http.ResponseWriter, r *http.Request, name string) {
	params, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeError(w, r, fmt.Errorf("%w: %w", errInvalidBody, err))
		return
	}

	if err = s.UpdatePreset(name, params); err != nil {
		s.writeError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// deletePresetByName deletes a preset by name
func (s *WebUIServer) deletePresetByName(w http.ResponseWriter, r *http.Request, name string) {
	if err := s.metricsReaderWriter.DeletePreset(name); err != nil {
		s.writeError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusOK)
}
