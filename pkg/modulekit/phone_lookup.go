package modulekit

import (
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/practice"
)

// PhoneLookupContact is one contact in a GET /api/v1/contacts/lookup-phone answer
// (CORE-43): the contact's id and name, the matching phone's id, and the open and
// on-hold matters the caller may read. A matter the caller can't read is left out, so a
// contact can come back with no matter.
type PhoneLookupContact = practice.PhoneMatch

// PhoneLookupMatter is one matter on a PhoneLookupContact, by its number and name.
type PhoneLookupMatter = practice.PhoneMatchMatter

// PhoneLookupPath is the core path that looks up e164, with the plus encoded so it isn't
// read as a space. It needs contacts:read.
func PhoneLookupPath(e164 string) string {
	return "/api/v1/contacts/lookup-phone?" + url.Values{"e164": {e164}}.Encode()
}
