// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"errors"

	"github.com/lib/pq"
)

// isInvalidUUID reports whether err is Postgres rejecting a malformed value for a UUID column (an ID from
// the URL that is not a UUID). Callers treat it as "not found".
func isInvalidUUID(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "22P02"
}
