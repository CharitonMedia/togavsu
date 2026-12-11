package supervisor

import (
	"errors"
	"strings"
)

// A module's records are read in a session signed in as the module (runAs). When
// Togavsu can't sign in as one, because the module is turned off and its login with it,
// or the database turns the sign-in away, Rows leaves only that module's items unread
// and reads every other table as usual. evaluate marks the unread items refused, and the
// items that need one of them too, so the detail view and a bring-back still work for
// the rest.

// carryModuleOffReason is why an item of a module whose login is off is refused.
const carryModuleOffReason = "This module is turned off, so its records can't be read until it is turned on again."

// carryNoSignInReason is why an item of a module the database won't sign Togavsu in as
// is refused.
const carryNoSignInReason = "Togavsu can't sign in as this module's database role, so its records can't be read until it can."

// carryNeedsUnreadReason is why an item that needs an unread one is refused.
const carryNeedsUnreadReason = "It needs a record of a module whose records can't be read now, so it can't be brought back until that module is turned on again."

// CarryUnreadError is what Rows returns, with the rows it could read, when it couldn't
// read some items because it can't sign in as their module. Items maps each such item's
// key to the reason.
type CarryUnreadError struct {
	Items map[string]string
}

func (e *CarryUnreadError) Error() string {
	return "Togavsu couldn't read " + plural(len(e.Items), "record", "records") + " of a module it can't sign in as. " + e.first()
}

// first is the reason of one unread item, the same for every call.
func (e *CarryUnreadError) first() string {
	best := ""
	for k := range e.Items {
		if best == "" || k < best {
			best = k
		}
	}
	return e.Items[best]
}

// add marks items unread for reason.
func (e *CarryUnreadError) add(items []CarryItem, reason string) {
	if e.Items == nil {
		e.Items = map[string]string{}
	}
	for _, it := range items {
		e.Items[it.Key] = reason
	}
}

// carrySignInError is a module read whose session the database turned away.
type carrySignInError struct {
	reason string
	err    error
}

func (e *carrySignInError) Error() string { return e.err.Error() }
func (e *carrySignInError) Unwrap() error { return e.err }

// carrySignInReason is the reason to give when psql's stderr says the database refused
// the module's sign-in, or "" when it says something else.
func carrySignInReason(stderr string) string {
	switch {
	case strings.Contains(stderr, "is not permitted to log in"):
		return carryModuleOffReason
	case strings.Contains(stderr, "password authentication failed"):
		return carryNoSignInReason
	}
	return ""
}

// carrySignInRefused is the reason err carries when it is a refused module sign-in, or
// "".
func carrySignInRefused(err error) string {
	var s *carrySignInError
	if errors.As(err, &s) {
		return s.reason
	}
	return ""
}

// carryUnreadMark refuses each unread item with its reason, then every item that needs
// one of them, following needs of needs (carryNeeds). An item already waiting or refused
// for another reason keeps that reason.
func carryUnreadMark(evals []carryEval, unread map[string]string) {
	var queue []*carryEval
	for i := range evals {
		e := &evals[i]
		if reason, ok := unread[e.item.Key]; ok {
			e.base, e.reason = CarryRefused, reason
			e.live, e.found = nil, false
			queue = append(queue, e)
		}
	}
	if len(queue) == 0 {
		return
	}
	needed := map[*carryEval][]*carryEval{}
	for e, ds := range carryNeeds(evals) {
		for _, d := range ds {
			needed[d] = append(needed[d], e)
		}
	}
	done := map[*carryEval]bool{}
	for _, e := range queue {
		done[e] = true
	}
	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]
		for _, e := range needed[d] {
			if done[e] {
				continue
			}
			done[e] = true
			if e.base == CarryPending || e.base == CarryConflict {
				e.base, e.reason = CarryRefused, carryNeedsUnreadReason
			}
			queue = append(queue, e)
		}
	}
}
