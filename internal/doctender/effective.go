package doctender

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Choice sources for an effective stage model. Inherited choices follow the AI tab's
// fast, strong and default labeling models. Overrides are explicit labeling,
// categorizing or per-task picks.
const (
	ChoiceInherited = "inherited"
	ChoiceOverride  = "override"
)

// StageChoice is the provider and model Doc Tender will use for one task, resolved
// with the same Route rules as a live call.
type StageChoice struct {
	Task     string `json:"task"`
	Check    bool   `json:"check"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Source   string `json:"source"`
	Setting  string `json:"setting"`
	Error    string `json:"error,omitempty"`
}

// EffectiveStages lists every Doc Tender stage model and check model from the current
// AI tab settings. Call records use these same routes.
func (r *Router) EffectiveStages(ctx context.Context) ([]StageChoice, error) {
	tasks := Tasks()
	out := make([]StageChoice, zero, len(tasks)*two)
	layaProvider, layaModel, layaOn := r.layaCategorizing(ctx)
	if a, on, err := r.decision(ctx); err == nil && on {
		layaProvider, layaModel, layaOn = a.Provider, a.Model, true
	}
	for _, task := range tasks {
		for _, check := range []bool{false, true} {
			choice := StageChoice{Task: task, Check: check}
			rt, err := r.Route(ctx, task, check)
			if err != nil {
				if check && errors.Is(err, ErrNoCheckModel) {
					choice.Source = ChoiceInherited
					choice.Setting = "ai.speech_to_text_model"
					out = append(out, choice)
					continue
				}
				choice.Error = err.Error()
			} else {
				choice.Provider, choice.Model = rt.Provider, rt.Model
			}
			if task == TaskCategorizing && !check && layaOn {
				choice.Provider, choice.Model, choice.Error = layaProvider, layaModel, ""
			}
			choice.Source, choice.Setting = r.choiceSource(ctx, task, check, layaOn)
			out = append(out, choice)
		}
	}
	return out, nil
}

// EffectiveStages resolves stage models from Doc Tender's settings, using the same
// router rules as processing.
func (s *Service) EffectiveStages(ctx context.Context) ([]StageChoice, error) {
	r := &Router{Settings: s.d.Settings, HTTP: s.d.Laya}
	if live, ok := s.d.Models.(*Router); ok {
		r.Connections = live.Connections
	}
	return r.EffectiveStages(ctx)
}

func (r *Router) choiceSource(ctx context.Context, task string, check, layaOn bool) (string, string) {
	if task == TaskCategorizing && !check && layaOn {
		if _, on, err := r.decision(ctx); err == nil && on {
			return ChoiceOverride, "ai.jobs." + JobDecision
		}
	}
	if jobs, on, err := r.jobs(ctx); on && err == nil && !(task == TaskCategorizing && !check && layaOn) {
		job := jobFor(jobs, task, check)
		if job == task {
			return ChoiceOverride, "ai.jobs." + job
		}
		return ChoiceInherited, "ai.jobs." + job
	}
	ov, err := r.overrides(ctx)
	if err != nil {
		return ChoiceInherited, ""
	}
	o := ov[task]
	if check {
		if o.CheckProvider != "" && o.CheckModel != "" {
			return ChoiceOverride, "ai.task_overrides"
		}
		return ChoiceInherited, checkSetting(task)
	}
	if task == TaskCategorizing && layaOn {
		return ChoiceInherited, "doctender.laya_url"
	}
	if o.Provider != "" && o.Model != "" {
		return ChoiceOverride, "ai.task_overrides"
	}
	if namedModelTask(task) {
		key := "ai.labeling_model"
		if task == TaskCategorizing {
			key = "ai.categorizing_model"
		}
		model, err := r.get(ctx, key)
		if err == nil && model != "" && model != domain.LabelingModel {
			return ChoiceOverride, key
		}
		return ChoiceInherited, key
	}
	if task == TaskTranscription {
		return ChoiceInherited, "ai.speech_to_text_model"
	}
	return ChoiceInherited, "ai.primary_strong_model"
}

func checkSetting(task string) string {
	if task == TaskTranscription {
		return "ai.speech_to_text_model"
	}
	return "ai.secondary_strong_model"
}

// DecisionModel reports whether the category model answers now, and the name it gives.
func (r *Router) DecisionModel(ctx context.Context) (string, bool) {
	base, err := r.get(ctx, "doctender.laya_url")
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if err != nil || base == "" || !settings.InternalAddress(base) {
		return "", false
	}
	model := r.peekLayaModel(ctx, base)
	return model, model != ""
}

// layaCategorizing reports the category model processing asks first when
// doctender.laya_url is set. The language-model route is the fallback.
func (r *Router) layaCategorizing(ctx context.Context) (string, string, bool) {
	base, err := r.get(ctx, "doctender.laya_url")
	if err != nil {
		return "", "", false
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" || !settings.InternalAddress(base) {
		return "", "", false
	}
	model := "laya"
	if id := r.peekLayaModel(ctx, base); id != "" {
		model = id
	}
	return "laya", model, true
}

func (r *Router) peekLayaModel(ctx context.Context, base string) string {
	wait := layaHealthWait()
	if wait <= zeroDuration {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
	if err != nil {
		return ""
	}
	client := categoryHTTPClient(r.HTTP, wait, req.URL.Scheme == "https")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return ""
	}
	var health struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(raw, &health); err != nil {
		return ""
	}
	if strings.TrimSpace(health.Model) == "" {
		return ""
	}
	return layaModel(layaAnswer{Model: health.Model})
}

// layaHealthWait is the optional display probe deadline. It uses the shortest
// allowed AI wait so a stalled category service cannot hold admin pages for
// ai.timeout, which defaults to 30 seconds and may be as long as 10 minutes.
func layaHealthWait() time.Duration {
	for _, def := range settings.Definitions() {
		if def.Key == "ai.timeout" && def.HasMin {
			return time.Duration(def.Min)
		}
	}
	return zeroDuration
}
