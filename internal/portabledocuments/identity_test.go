package portabledocuments

import (
	"errors"
	"strings"
	"testing"
)

// The import accepts the approved source system and dataset names as source
// registration does, inner spaces included, and passes them on unchanged.
// Every other identity check is unchanged.
func TestReadyReviewAcceptsApprovedSourceNames(t *testing.T) {
	review := Review{Confirmed: true, DisplayName: "Letter.pdf", MatterID: destID(t, 1)}
	for _, id := range []Identity{
		{InstallationID: "install-1", SourceSystem: "Legacy DMS", DatasetID: "Smith Firm 2019 export"},
		{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: strings.Repeat("s", maxSourceLabel), DatasetID: "dataset-1"},
	} {
		if err := readyReview(review, id); err != nil {
			t.Errorf("%+v: %v", id, err)
		}
	}
	for _, id := range []Identity{
		{InstallationID: "install 1", SourceSystem: "Legacy DMS", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: " Legacy DMS", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: "Legacy DMS ", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: "Legacy\tDMS", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: "Legacy/DMS", DatasetID: "dataset-1"},
		{InstallationID: "install-1", SourceSystem: "Legacy DMS", DatasetID: ""},
		{InstallationID: "install-1", SourceSystem: "Legacy DMS", DatasetID: ".."},
		{InstallationID: "install-1", SourceSystem: strings.Repeat("s", maxSourceLabel+1), DatasetID: "dataset-1"},
	} {
		if err := readyReview(review, id); !errors.Is(err, ErrRejected) {
			t.Errorf("%+v: %v", id, err)
		}
	}
}
