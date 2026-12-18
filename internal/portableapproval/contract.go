package portableapproval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

// contactsTableVersion is the latest migration that changes the contacts
// table: internal/db/migrations/2150_contact_creation_provenance.sql. A later
// migration that changes that table has to change this value, or an approval
// bound to the older table could be reused. This is the table contract, not
// a version of one destination row.
const contactsTableVersion = "2150"

// Contract is the destination contact contract this process can source.
// SchemaSHA256 covers the portable contacts schema document. TableVersion
// names the contacts table migration above. Neither field is a destination
// contact id.
type Contract struct {
	FormatVersion string
	SchemaSHA256  string
	TableVersion  string
}

// ContractReader supplies that contract. The installed reader uses
// portabledata and contactsTableVersion.
type ContractReader interface {
	ContactsContract(context.Context) (Contract, error)
}

type installedContract struct{}

func (installedContract) ContactsContract(ctx context.Context) (Contract, error) {
	if err := ctx.Err(); err != nil {
		return Contract{}, err
	}
	version, sum := portabledata.ContactsImportContract()
	if version == "" || len(sum) != hex.EncodedLen(sha256.Size) || contactsTableVersion == "" {
		return Contract{}, ErrUnavailable
	}
	return Contract{FormatVersion: version, SchemaSHA256: sum, TableVersion: contactsTableVersion}, nil
}
