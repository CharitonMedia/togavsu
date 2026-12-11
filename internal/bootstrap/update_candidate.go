package bootstrap

import (
	"os"
	"strings"
)

// UpdateCandidate is the core's container name when the supervisor started it as
// an update's new core (TOGAVSU_UPDATE_CANDIDATE); empty otherwise. Such a core
// asks the supervisor by that name whether it is still held.
func UpdateCandidate() string { return strings.TrimSpace(os.Getenv("TOGAVSU_UPDATE_CANDIDATE")) }
