package agent

import (
	"context"
	"errors"
)

func (m *StrataManager) LongContextTarget(profileID string, version int) (LongContextTarget, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.profile.Strata
	if m.lifetime == nil || !m.live.APIReady || m.lifetime.target == "" ||
		m.live.LoadedProfileID != profileID || m.live.LoadedProfileVersion != version ||
		s == nil || s.Parallel != 4 || s.KV != "int8" || m.live.StrataContextWindow < 262144+512+1 {
		return LongContextTarget{}, false
	}
	if m.batchContext == nil {
		m.batchContext, m.cancelBatchContext = context.WithCancel(context.Background())
	}
	url, model, instance := m.lifetime.target, m.profile.UpstreamModel, m.lifetime.instance
	return LongContextTarget{URL: url, Context: m.batchContext, Timing: func(ctx context.Context) (strataTimingSnapshot, bool) {
		var snap strataTimingSnapshot
		err := m.strataProbe(ctx, url, "/v1/telemetry", &snap)
		return snap, err == nil && instance != "" && snap.Instance.ID == instance && snap.Instance.State == "ready" && snap.Activity.LastSeq != nil
	}, Idle: func(ctx context.Context) (bool, error) {
		var status struct {
			Service  string `json:"service"`
			Model    string `json:"model"`
			Loaded   bool   `json:"loaded"`
			Activity struct {
				InFlight *int `json:"in_flight"`
			} `json:"activity"`
			Concurrency struct {
				Serving int `json:"serving"`
			} `json:"concurrency"`
		}
		if err := m.strataProbe(ctx, url, "/v1/status", &status); err != nil {
			return false, err
		}
		if status.Service != "strata" || status.Model != model || !status.Loaded || status.Concurrency.Serving != 4 || status.Activity.InFlight == nil || *status.Activity.InFlight < 0 {
			return false, errors.New("Strata idle status unavailable")
		}
		return *status.Activity.InFlight == 0, nil
	}}, true
}
