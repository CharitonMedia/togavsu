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
	JobModules  = "modules"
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

// Assigned is the administrator's choice for one job.
type Assigned struct {
	Route
	Effort string
}

// Connections gives a Router the connections and jobs from the AI screen.
type Connections interface {
	// Jobs returns the choices by job. Without an everyday model none is in use yet, and
	// the older provider settings still decide.
	Jobs(ctx context.Context) (map[string]Assigned, error)
	Health(ctx context.Context, connection string) error
	Call(ctx context.Context, to Assigned, req Request) (Response, error)
}

func (r *Router) jobs(ctx context.Context) (map[string]Assigned, bool, error) {
	if r.Connections == nil {
		return nil, false, nil
	}
	jobs, err := r.Connections.Jobs(ctx)
	return jobs, jobs[JobEveryday].Model != "", err
}

// Tasks lists Doc Tender's own model tasks.
func Tasks() []string {
	return []string{TaskOCR, TaskPhoto, TaskGrouping, TaskTranscription, TaskLabeling, TaskCategorizing}
}

// jobFor finds the job that decides a task: the task's own, or the one it follows. Speech
// needs a speech model, so it follows nothing.
func jobFor(jobs map[string]Assigned, task string, check bool) string {
	switch {
	case check:
		for _, job := range []string{JobCheck, JobBackup} {
			if jobs[job].Model != "" {
				return job
			}
		}
		return JobEveryday
	case task == TaskTranscription:
		return JobSpeech
	case jobs[task].Model != "":
		return task
	case !slices.Contains(Tasks(), task) && jobs[JobModules].Model != "":
		return JobModules
	}
	return JobEveryday
}

// assigned resolves a task from the AI screen's jobs alone. It never falls through to the
// older provider settings.
func assigned(jobs map[string]Assigned, task string, check bool) (Assigned, error) {
	if check && task == TaskTranscription {
		return Assigned{}, ErrNoCheckModel
	}
	a := jobs[jobFor(jobs, task, check)]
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
