package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// known holds every setting env has looked up, so a new setting needs no second list.
var known = map[string]bool{}

// notServer holds names that are set next to the server but belong to something else.
var notServer = map[string]bool{
	// Compose files and their overrides.
	"SUTRA_IMAGE": true, "SUTRA_HELLO_IMAGE": true, "SUTRA_POSTGRES_IMAGE": true,
	"SUTRA_CPUS": true, "SUTRA_MEM": true,
	// Workers and other clients.
	"SUTRA_URL": true, "SUTRA_API_KEY": true, "SUTRA_NAMESPACE": true,
}

// serviceLink matches what Kubernetes adds to a pod for a Service called "sutra" or "sutra-<something>",
// such as the ones that end in _SERVICE_HOST and _PORT_7233_TCP. Compose has its own setting that ends in _PORT.
var serviceLink = regexp.MustCompile(`^SUTRA_([A-Z0-9_]+_)?(SERVICE_HOST|SERVICE_PORT(_[A-Z0-9_]+)?|PORT(_[0-9]+_(TCP|UDP|SCTP)(_(PROTO|PORT|ADDR))?)?)$`)

// UnknownSettings returns one warning for each SUTRA_ name that is not a setting. It takes names without
// values, because a misspelled variable may hold a key. Call it after Load, which collects the real names.
func UnknownSettings(names []string) []string {
	var warnings []string
	for _, name := range names {
		if !strings.HasPrefix(name, "SUTRA_") || known[name] || notServer[name] || serviceLink.MatchString(name) ||
			strings.HasPrefix(name, "SUTRA_MCP_") || strings.HasPrefix(name, "SUTRA_TEST_") { // testfault and test runs
			continue
		}
		warning := fmt.Sprintf("%s is not a known setting and has no effect.", name)
		if near := closest(name); near != "" {
			warning += fmt.Sprintf(" Did you mean %s?", near)
		}
		warnings = append(warnings, warning)
	}
	slices.Sort(warnings)
	return warnings
}

// closest returns the real setting most like name, or "" when none is close. Two edits are allowed,
// and more in a long name: one for every four characters after the prefix.
func closest(name string) string {
	best, limit := "", max(2, (len(name)-len("SUTRA_"))/4)
	for setting := range known {
		d := editDistance(name, setting)
		if d < limit || d == limit && (best == "" || setting < best) {
			best, limit = setting, d
		}
	}
	return best
}

// editDistance counts the characters to add, remove or replace to turn a into b.
func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := diagonal
			if a[i] != b[j] {
				cost++
			}
			diagonal = row[j+1]
			row[j+1] = min(cost, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(b)]
}
