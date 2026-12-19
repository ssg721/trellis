package core

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
)

// IdempotencyToken is the token for one provider call:
// hash(node_id, desired_version, operation, call). A call repeated because
// its answer was lost carries the same token, so a cloud that dedupes on it
// (an AWS ClientToken, for example) can't create a second resource. A new
// desired version, another operation or a call after a certain answer gets a
// new one: a cloud may answer a token it has seen with the old result. 32 hex
// characters: within every AWS ClientToken limit.
func IdempotencyToken(nodeID string, desiredVersion int64, operation string, call int64) string {
	sum := sha256.Sum256([]byte(nodeID + "\x00" + strconv.FormatInt(desiredVersion, 10) + "\x00" + operation +
		"\x00" + strconv.FormatInt(call, 10)))
	return hex.EncodeToString(sum[:16])
}
