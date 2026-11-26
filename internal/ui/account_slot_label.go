package ui

import (
	"regexp"
	"strconv"
	"strings"
)

// Empty metadata means no explicit slot, not a claim about the running login.
func storedAccountLabel(account string) string {
	if account == "" {
		return "inherited"
	}
	return strconv.Quote(account)
}

const storedAccountPrefix = " ["

var plainAccountSlot = regexp.MustCompile(`^[[:alnum:]_.-]+$`)

// Immutable presentation travels with the raw slot in the render snapshot.
// Width-independent quoting is shared across rows with the same stored slot.
type accountPresentation struct {
	label  string
	badge  string
	width  int
	quoted bool
}

// slotsConfigured reports whether this machine has any named account slot. An
// empty stored slot only carries information when it could have been something
// else, so on a single-login machine the inherited badge is suppressed entirely
// (zero value: no badge, no width). An explicit slot always renders — a session
// can hold a slot whose profile was since removed from config.toml, and hiding
// that would misreport which config dir the session actually runs on.
func newAccountPresentation(account string, slotsConfigured bool) accountPresentation {
	if account == "" && !slotsConfigured {
		return accountPresentation{}
	}
	label := storedAccountLabel(account)
	badgeLabel, quoted := label, account != ""
	// Keep the inherited label distinct from an explicitly named slot.
	if account != "inherited" && plainAccountSlot.MatchString(account) {
		badgeLabel, quoted = account, false
	}
	return accountPresentation{
		label:  label,
		badge:  storedAccountPrefix + badgeLabel + "]",
		width:  len(storedAccountPrefix) + cellWidth(badgeLabel) + 1,
		quoted: quoted,
	}
}

// Quote before styling/truncation so terminal controls cannot become commands.
// Keep the delimiters visible even when a long account needs an ellipsis.
func (p accountPresentation) fit(budget int) (string, int) {
	if p.width <= budget {
		return p.badge, p.width
	}
	available := budget - len(storedAccountPrefix) - 1
	if available < 1 {
		return "", 0
	}
	label := strings.TrimSuffix(strings.TrimPrefix(p.badge, storedAccountPrefix), "]")
	if p.quoted {
		if available < 3 {
			return "", 0
		}
		label = "\"" + cellTruncate(label[1:len(label)-1], available-2, "…") + "\""
	} else {
		label = cellTruncate(label, available, "…")
	}
	return storedAccountPrefix + label + "]", len(storedAccountPrefix) + cellWidth(label) + 1
}
