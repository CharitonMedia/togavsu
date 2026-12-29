package core

import (
	"context"
	"log"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
)

// pasuHelpDesk makes Pasu the firm's help desk for Togavsu itself: a question about how
// something works here brings the sections of the guide that answer it, for the model to
// answer from. It works with every model, since it asks for no tools, and sends only the
// guide's own text, the names of the modules turned on and the person's roles.
//
// before is the person's question before this one. screen is the path of the page they are
// on, when the caller knows it. A guide that can't be read never stops a reply.
func (a *App) pasuHelpDesk(ctx context.Context, p domain.Principal, text, before, screen string) help.Briefing {
	if a.UI == nil || a.UI.Help == nil {
		return help.Briefing{}
	}
	b, err := a.UI.Help.Brief(ctx, p, help.Question{Text: text, Before: before, Screen: screen})
	if err != nil {
		log.Printf("core: the guide could not be read for a question to Pasu: %v", err)
		return help.Briefing{}
	}
	return b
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
