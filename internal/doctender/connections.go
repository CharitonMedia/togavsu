package doctender

import (
	"context"
	"slices"
	"strings"
)

// Jobs on the AI screen. Every other job name is a Doc Tender task with its own model.
const (
	JobEveryday = "everyday"
	JobCheck    = "check"
	JobBackup   = "backup"
	JobSpeech   = "speech"
	// JobSpeechAgain hears a recording once more, when the first transcript left a gap.
	JobSpeechAgain = "speech_again"
	// JobDecision picks a document's folder before a language model is asked.
	JobDecision = "decision"
	// JobVoice types what a person says into the chat box.
	JobVoice = "voice"
	// JobMeeting finds the assignments in what is said in a staff meeting.
	JobMeeting = "meeting"
	JobModules = "modules"
)

// connectionPrefix marks a route to a connection from the AI screen, apart from the four
// older provider settings.
const connectionPrefix = "connection:"

// ConnectionRoute names a connection as a route's provider.
func ConnectionRoute(id string) string { return connectionPrefix + id }

// ConnectionID reads it back.
func ConnectionID(provider string) (string, bool) {
	return strings.CutPrefix(provider, connectionPrefix)
}

// Assigned is the administrator's choice for one job. Without a model the job waits for one:
// its connection was removed, and it goes nowhere else meanwhile.
type Assigned struct {
	Route
	Effort string
}

// Connections gives a Router the connections and jobs from the AI screen.
type Connections interface {
	// Jobs returns the choices by job. Without an everyday entry none is in use yet, and
	// the older provider settings still decide.
	Jobs(ctx context.Context) (map[string]Assigned, error)
	Health(ctx context.Context, connection string) error
	// Address is where a connection sends recordings; empty when it can't say.
	Address(ctx context.Context, connection string) string
	Call(ctx context.Context, to Assigned, req Request) (Response, error)
}

func (r *Router) jobs(ctx context.Context) (map[string]Assigned, bool, error) {
	if r.Connections == nil {
		return nil, false, nil
	}
	jobs, err := r.Connections.Jobs(ctx)
	_, on := jobs[JobEveryday]
	return jobs, on, err
}

// Tasks lists Doc Tender's own model tasks.
func Tasks() []string {
	return []string{TaskOCR, TaskPhoto, TaskGrouping, TaskTranscription, TaskLabeling, TaskCategorizing}
}

// CheckJob is the job that gives one task its own second opinion.
func CheckJob(task string) string { return JobCheck + "_" + task }

// jobFor finds the job that decides a task: the task's own, or the one it follows. Speech
// needs a speech model, so it follows nothing.
func jobFor(jobs map[string]Assigned, task string, check bool) string {
	has := func(job string) bool { _, ok := jobs[job]; return ok }
	switch {
	case check && task == TaskTranscription:
		return JobSpeechAgain
	case check:
		for _, job := range []string{CheckJob(task), JobCheck, JobBackup} {
			if has(job) {
				return job
			}
		}
		return JobEveryday
	case task == TaskTranscription:
		return JobSpeech
	case has(task):
		return task
	case task != JobMeeting && !slices.Contains(Tasks(), task) && has(JobModules):
		return JobModules
	}
	return JobEveryday
}

// assigned resolves a task from the AI screen's jobs alone. It never falls through to the
// older provider settings.
func assigned(jobs map[string]Assigned, task string, check bool) (Assigned, error) {
	a := jobs[jobFor(jobs, task, check)]
	if check && task == TaskTranscription && a.Model == "" {
		return Assigned{}, ErrNoCheckModel
	}
	if a.Model == "" {
		return Assigned{}, ErrNoAI
	}
	return a, nil
}

// effort returns the thinking level that goes with a route on the AI screen.
func effort(jobs map[string]Assigned, task string, check bool, rt Route) string {
	for _, job := range []string{jobFor(jobs, task, check), JobBackup} {
		if jobs[job].Route == rt {
			return jobs[job].Effort
		}
	}
	return ""
}
