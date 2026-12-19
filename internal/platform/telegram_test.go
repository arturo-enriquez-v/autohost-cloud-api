// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package platform

import (
	"strings"
	"testing"
)

// A failed request must not carry the bot token: the error is logged and used to be returned to clients.
func TestSendTelegramMessageErrorHidesToken(t *testing.T) {
	old := telegramAPIBase
	telegramAPIBase = "http://127.0.0.1:1" // nothing listens there
	t.Cleanup(func() { telegramAPIBase = old })

	const token = "123456:SECRET-token-value_abcdefghijkl"
	err := SendTelegramMessage(token, "42", "hi")
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaks the bot token: %v", err)
	}
}
