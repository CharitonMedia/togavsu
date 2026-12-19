package portabledocuments

import (
	"errors"
	"strings"
	"testing"
)

// The import accepts the approved source system and dataset names under the
// one rule source registration, staging, and approval use, and passes them on
// unchanged: inner spaces, a slash, a backslash, and dots included. Every
// other identity check is unchanged.
func TestReadyReviewAcceptsApprovedSourceNames(t *testing.T) {
	review := Review{Confirmed: true, DisplayName: "Letter.pdf", MatterID: destID(t, 1)}
	for _, id := range []Identity{
		{InstallationID: "install-1", SourceSystem: "Legacy DMS", DatasetID: "Smith Firm 2019 export"},
		{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: `Legacy\DMS`, DatasetID: "Smith/2019"},
		{InstallationID: "install-1", SourceSystem: "Legacy DMS", DatasetID: ".."},
		{InstallationID: "install-1", SourceSystem: strings.Repeat("s", 1<<8), DatasetID: "dataset-1"},
	} {
		if err := readyReview(review, id); err != nil {
			t.Errorf("%+v: %v", id, err)
		}
	}
	for _, id := range []Identity{
		{InstallationID: "install 1", SourceSystem: "Legacy DMS", DatasetID: "dataset-1"},
		{InstallationID: "install/1", SourceSystem: "Legacy DMS", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: " Legacy DMS", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: "Legacy DMS ", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: "Legacy\tDMS", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: "Legacy\xffDMS", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: "Legacy DMS", DatasetID: ""},
		{InstallationID: "install-1", SourceSystem: "Legacy DMS", DatasetID: "Smith\x002019"},
		{InstallationID: "install-1", SourceSystem: strings.Repeat("s", 1<<8+1), DatasetID: "dataset-1"},
	} {
		if err := readyReview(review, id); !errors.Is(err, ErrRejected) {
			t.Errorf("%+v: %v", id, err)
		}
	}
}
