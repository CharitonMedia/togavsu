package core

import (
	"context"
	"log"
	"slices"

	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// pasuHelpDesk makes Pasu the firm's help desk for Togavsu itself: a question about how
// something works here brings the sections of the guide that answer it, for the model to
// answer from, or the guide's start page, from which the model opens the pages it needs. It
// works with every model, since it asks for no tools, and sends only the guide's own text, the
// names of the modules turned on and the person's roles. What the firm wrote itself on the Help
// page can name anyone, so it goes only to a connection that may read client files: one that
// allow finds approved for them, or, with no allow, the connection of work that is a client's.
//
// A guide that can't be read never stops a reply.
func (a *App) pasuHelpDesk(ctx context.Context, p domain.Principal, q help.Question, route pasuChatRoute, allow pasuCatalogAccess) help.Briefing {
	if a.UI == nil || a.UI.Help == nil {
		return help.Briefing{}
	}
	q.Firm = route.class == inference.Protected
	if !q.Firm && allow != nil {
		cleared, err := a.pasuApprovedModels(ctx, p, route.key.Operation, inference.Protected, allow)
		q.Firm = err == nil && slices.ContainsFunc(cleared, func(m pasuApprovedModel) bool { return m.Key == route.key })
	}
	b, err := a.UI.Help.Brief(ctx, p, q)
	if err != nil {
		log.Printf("core: the guide could not be read for a question to Pasu: %v", err)
		return help.Briefing{}
	}
	return b
}

// noPage is the reply when a model asked for pages of the guide and never answered.
const noPage = "I couldn't find that in the guide. [Help & Training](/help) has all of its pages."

// callPasuWithGuide asks the model, and when it answers with pages of the guide that it wants to
// read, gives it those and asks again. Every ask is authorized on its own, like the first. The
// person sees the answer, never the asking for pages. Before anything that the firm wrote itself
// goes out, protect has to make the conversation a protected one, and the ask is then sent as one.
func (a *App) callPasuWithGuide(ctx context.Context, actor domain.Principal, req inference.Request, prompt doctender.Request, guide *help.Briefing, protect func() error,
	authorize func(context.Context, inference.Key, inference.DataClass) error) (doctender.Response, []inference.Attempt, error) {
	if guide.Prompt == "" {
		return a.callPasuInference(ctx, actor, req, prompt, authorize)
	}
	shown := help.Opener{Show: prompt.Words}
	if prompt.Words != nil {
		prompt.Words = shown.Add
	}
	var attempts []inference.Attempt
	promptTokens, completionTokens := none, none
	for {
		if guide.HoldsFirmHelp() && req.Class != inference.Protected {
			if protect == nil {
				return doctender.Response{}, attempts, inference.ErrDenied
			}
			if err := protect(); err != nil {
				return doctender.Response{}, attempts, err
			}
			req.Class = inference.Protected
		}
		resp, tried, err := a.callPasuInference(ctx, actor, req, prompt, authorize)
		attempts = append(attempts, tried...)
		shown.Next()
		promptTokens += resp.PromptTokens
		completionTokens += resp.CompletionTokens
		resp.PromptTokens, resp.CompletionTokens = promptTokens, completionTokens
		if err != nil {
			return resp, attempts, err
		}
		rest, pages := guide.Wants(resp.Text)
		more := guide.Open(pages)
		if more == "" {
			if resp.Text = rest; rest == "" {
				resp.Text = noPage
			}
			return resp, attempts, nil
		}
		prompt.Parts = append(slices.Clone(prompt.Parts), doctender.Part{Text: more})
	}
}

// pasuLastQuestion is the person's own message before this one.
func pasuLastQuestion(history []pasuChatMessageView) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" {
			return history[i].Body
		}
	}
	return ""
}
