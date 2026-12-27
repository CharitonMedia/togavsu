package doctender

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/domain"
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
	tasks := []string{TaskOCR, TaskPhoto, TaskGrouping, TaskTranscription, TaskLabeling, TaskCategorizing}
	out := make([]StageChoice, zero, len(tasks)*two)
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
			choice.Source, choice.Setting = r.choiceSource(ctx, task, check)
			out = append(out, choice)
		}
	}
	return out, nil
}

// EffectiveStages resolves stage models from Doc Tender's settings, using the same
// router rules as processing.
func (s *Service) EffectiveStages(ctx context.Context) ([]StageChoice, error) {
	return (&Router{Settings: s.d.Settings}).EffectiveStages(ctx)
}

func (r *Router) choiceSource(ctx context.Context, task string, check bool) (string, string) {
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
