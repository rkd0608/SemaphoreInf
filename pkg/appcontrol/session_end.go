package appcontrol

import (
	"encoding/hex"
	"strings"
)

// EndedByOrg is the close reason for an authorized organization session end.
const EndedByOrg = "ended_by_org"

func ValidSessionID(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
