package accounts

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"time"

	"github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/aeon"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var modelID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$")

// DiscoverModels is the same read-only lookup used by registration and on-demand diagnostics.
func DiscoverModels(ctx context.Context, c aeon.Client) (pluginapi.ModelResponse, error) {
	var r struct {
		Data struct {
			Values []struct {
				ID, Model, DisplayName            string
				Hidden                            bool
				InputModalities, OutputModalities struct{ Values []string }
				SupportedReasoningEfforts         struct {
					Values []struct{ ReasoningEffort string }
				}
				ContextWindow, MaxOutputTokens json.Number
			}
		}
	}
	if err := c.Unary(ctx, aeon.Discovery+"ListModels", map[string]int{"limit": 100}, &r); err != nil {
		return pluginapi.ModelResponse{}, aeon.WireError(err)
	}
	if r.Data.Values == nil {
		return pluginapi.ModelResponse{}, aeon.Fail(502, "upstream_error", "missing Aeon model list")
	}
	out := pluginapi.ModelResponse{Provider: provider, Models: []pluginapi.ModelInfo{}}
	seen := map[string]bool{}
	for _, m := range r.Data.Values {
		id := m.ID
		if id == "" {
			id = m.Model
		}
		if !modelID.MatchString(id) || m.Hidden || seen[id] {
			continue
		}
		if !textCapable(m.InputModalities.Values, "INPUT_MODALITY_TEXT") || !textCapable(m.OutputModalities.Values, "OUTPUT_MODALITY_TEXT") {
			continue
		}
		seen[id] = true
		name := m.DisplayName
		if name == "" {
			name = id
		}
		info := pluginapi.ModelInfo{ID: provider + "/" + id, Name: id, Object: "model", OwnedBy: provider, Type: provider, DisplayName: name, SupportedInputModalities: []string{"text"}, SupportedOutputModalities: []string{"text"}}
		// Let CPA apply its thinking policy using the account's live capabilities,
		// rather than maintaining a separate static catalog or effort table.
		var levels []string
		for _, effort := range m.SupportedReasoningEfforts.Values {
			switch level := effort.ReasoningEffort; level {
			case "low", "medium", "high", "xhigh", "max":
				if !slices.Contains(levels, level) {
					levels = append(levels, level)
				}
			}
		}
		if len(levels) > 0 {
			info.Thinking = &pluginapi.ThinkingSupport{Levels: levels}
		}
		if n, err := m.ContextWindow.Int64(); err == nil && n > 0 {
			info.ContextLength = n
		}
		if n, err := m.MaxOutputTokens.Int64(); err == nil && n > 0 {
			info.MaxCompletionTokens = n
		}
		out.Models = append(out.Models, info)
	}
	return out, nil
}

func textCapable(modes []string, wireName string) bool {
	return len(modes) == 0 || slices.Contains(modes, wireName) || slices.Contains(modes, "text")
}

type window struct{ UsedPercent, ResetsAt json.Number }
type limits struct {
	PlanType           string
	Primary, Secondary *window
}

func quota(ctx context.Context, c aeon.Client) (any, error) {
	var r struct {
		RateLimits          *limits
		RateLimitsByLimitID struct{ Values struct{ Codex *limits } }
	}
	if err := c.Unary(ctx, aeon.Discovery+"ReadAccountRateLimits", struct{}{}, &r); err != nil {
		return nil, aeon.WireError(err)
	}
	l := r.RateLimits
	if l == nil {
		l = r.RateLimitsByLimitID.Values.Codex
	}
	if l == nil {
		return nil, aeon.Fail(502, "upstream_error", "missing Aeon quota")
	}
	out := pluginapi.QuotaFetchResponse{}
	if l.PlanType != "" {
		out.Subscription = &pluginapi.QuotaSubscription{Plan: l.PlanType}
	}
	group := pluginapi.QuotaGroup{DisplayName: "Codex Aeon"}
	for i, w := range []*window{l.Primary, l.Secondary} {
		if w == nil {
			continue
		}
		used, err := w.UsedPercent.Float64()
		if err != nil || used < 0 || used > 100 {
			continue
		}
		b := pluginapi.QuotaBucket{Window: []string{"primary", "secondary"}[i], RemainingFraction: (100 - used) / 100}
		if ts, e := w.ResetsAt.Int64(); e == nil && ts > 0 {
			b.ResetTime = time.Unix(ts, 0).UTC().Format(time.RFC3339)
		}
		group.Buckets = append(group.Buckets, b)
	}
	if len(group.Buckets) > 0 {
		out.Groups = []pluginapi.QuotaGroup{group}
	}
	return out, nil
}
