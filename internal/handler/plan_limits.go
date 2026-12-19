// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
)

// planLimits enforces the users' plan limits in every handler that creates a limited resource. It is set
// once at startup (UsePlanLimits); nil means no limits, as in handler tests that do not set it.
var planLimits *identity.PlanService

// UsePlanLimits sets the plan service the handlers check limits with.
func UsePlanLimits(s *identity.PlanService) { planLimits = s }

// acquireLimit checks that userID can add `add` of a resource and holds their lock until release, so the
// caller creates it before anyone else checks. It writes the response and returns ok=false when the plan
// does not allow it. Always call release.
func acquireLimit(w http.ResponseWriter, userID string, res identity.Resource, add int64) (release func(), ok bool) {
	release, err := planLimits.Acquire(userID, res, add)
	if err != nil {
		writeLimitError(w, err, res)
		return release, false
	}
	return release, true
}

// checkLimit is acquireLimit without holding anything, for long operations (uploads) and for early checks
// that are repeated when the resource is created.
func checkLimit(w http.ResponseWriter, userID string, res identity.Resource, add int64) bool {
	if err := planLimits.Check(userID, res, add); err != nil {
		writeLimitError(w, err, res)
		return false
	}
	return true
}

func writeLimitError(w http.ResponseWriter, err error, res identity.Resource) {
	if errors.Is(err, identity.ErrLimitReached) {
		response.RespondError(w, http.StatusForbidden, err.Error())
		return
	}
	log.Printf("[ERROR] plan limit check (%s): %v", res, err)
	response.RespondError(w, http.StatusInternalServerError, "internal error")
}
