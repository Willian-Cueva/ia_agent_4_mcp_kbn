package trello

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/httpkit"
	"github.com/sortie-ai/sortie/internal/registry"
)

// candidateFilter is the parsed tracker.query_filter fragment. It is a
// URL query fragment: assignee selects one member (the literal "me" for
// the credential's account, or a Trello username), label is repeatable
// with every named label required, and exclude_label is repeatable with every
// named label forbidden. Any other key is a config error at
// construction, never silently dropped. Keys are case-sensitive; a label
// value must be non-empty.
type candidateFilter struct {
	assigneeValue string // "" when unset; "me" or a username otherwise
	labels        []string
	excluded      []string
}

func (f candidateFilter) hasAssignee() bool { return f.assigneeValue != "" }

// parseQueryFilter parses the tracker.query_filter URL fragment and
// reports the first fault as a [*domain.TrackerError] of kind
// [domain.ErrTrackerPayload] that names the offending key only, never
// its value, so a credential can never ride in the message.
func parseQueryFilter(raw string) (candidateFilter, error) {
	var out candidateFilter
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out, nil
	}
	raw = strings.TrimPrefix(raw, "?")
	if raw == "" {
		return out, nil
	}
	// Walk the fragment in order so a repeated assignee is a fault and an
	// unknown key is reported by name. Each pair is decoded explicitly so
	// an empty value is a fault rather than a silently dropped key.
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		rawKey, rawValue, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			return candidateFilter{}, &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: "query_filter is not a valid URL query fragment",
			}
		}
		value, err := url.QueryUnescape(rawValue)
		if err != nil {
			return candidateFilter{}, &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: "query_filter is not a valid URL query fragment",
			}
		}
		switch key {
		case "assignee":
			if out.assigneeValue != "" {
				return candidateFilter{}, &domain.TrackerError{
					Kind:    domain.ErrTrackerPayload,
					Message: "query_filter: assignee may appear only once",
				}
			}
			if value == "" {
				return candidateFilter{}, &domain.TrackerError{
					Kind:    domain.ErrTrackerPayload,
					Message: "query_filter: assignee value must not be empty",
				}
			}
			out.assigneeValue = value
		case "label":
			if value == "" {
				return candidateFilter{}, &domain.TrackerError{
					Kind:    domain.ErrTrackerPayload,
					Message: "query_filter: label value must not be empty",
				}
			}
			out.labels = append(out.labels, value)
		case "exclude_label":
			if strings.TrimSpace(value) == "" {
				return candidateFilter{}, &domain.TrackerError{
					Kind:    domain.ErrTrackerPayload,
					Message: "query_filter: exclude_label value must not be empty",
				}
			}
			out.excluded = append(out.excluded, value)
		default:
			return candidateFilter{}, &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: fmt.Sprintf("query_filter: unsupported key %q; supported keys are assignee, label, and exclude_label", key),
			}
		}
	}
	return out, nil
}

// normalizeProject reduces a configured tracker.project to the board ref
// the REST routes take: a board id, a short link, or the short link of a
// board URL (https://trello.com/b/<shortLink>/...). A value that is
// neither raises a payload error naming tracker.project.
func normalizeProject(project string) (string, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return "", &domain.TrackerError{
			Kind:    domain.ErrMissingTrackerProject,
			Message: "missing required config key: project",
		}
	}
	ref := project
	if strings.Contains(ref, "://") {
		parsed, err := url.Parse(ref)
		if err != nil || parsed.Hostname() == "" {
			return "", &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: "tracker.project must be a board id, a board short link, or a board URL",
			}
		}
		parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
		if len(parts) < 2 || parts[0] != "b" || parts[1] == "" {
			return "", &domain.TrackerError{
				Kind:    domain.ErrTrackerPayload,
				Message: "tracker.project board URL must look like https://trello.com/b/<shortLink>/...",
			}
		}
		ref = parts[1]
	}
	if ref == "" || strings.ContainsAny(ref, " \t\r\n/?#") {
		return "", &domain.TrackerError{
			Kind:    domain.ErrTrackerPayload,
			Message: "tracker.project must be a board id or short link without whitespace, slashes, or query/fragment characters",
		}
	}
	return ref, nil
}

// validateConfig checks Trello-specific configuration constraints for
// the offline validate pipeline. It mirrors the constructor's rules and
// never places the api_key value in a diagnostic message. The endpoint
// is optional here (it defaults to https://api.trello.com/1), so an
// empty endpoint reports nothing; a present one must parse as a usable
// base URL through the shared endpoint parser.
func validateConfig(fields registry.TrackerConfigFields) []registry.ValidationDiag {
	var diags []registry.ValidationDiag

	if fields.Endpoint != "" {
		if _, ok := httpkit.ParseEndpoint(fields.Endpoint); !ok {
			diags = append(diags, registry.ValidationDiag{
				Severity: string(registry.SeverityError),
				Check:    "tracker.endpoint.invalid",
				Message:  "tracker.endpoint must be a URL with a scheme and host",
			})
		}
	}

	if fields.APIKey != "" && !apiKeyFormatOK(fields.APIKey) {
		diags = append(diags, registry.ValidationDiag{
			Severity: string(registry.SeverityError),
			Check:    "tracker.api_key.trello_format",
			Message:  "tracker.api_key must be in <key>:<token> format",
		})
	}

	if fields.Project != "" {
		if _, err := normalizeProject(fields.Project); err != nil {
			diags = append(diags, registry.ValidationDiag{
				Severity: string(registry.SeverityError),
				Check:    "tracker.project.trello_format",
				Message:  "tracker.project must be a board id, or the short link or address of a board",
			})
		}
	}

	if _, err := parseQueryFilter(fields.QueryFilter); err != nil {
		if te, ok := err.(*domain.TrackerError); ok {
			diags = append(diags, registry.ValidationDiag{
				Severity: string(registry.SeverityError),
				Check:    "tracker.query_filter.invalid",
				Message:  "tracker.query_filter: " + te.Message,
			})
		}
	}

	diags = append(diags, registry.DiagStateLabelElements("tracker.active_states", fields.ActiveStates, registry.SeverityWarning)...)
	diags = append(diags, registry.DiagStateLabelElements("tracker.terminal_states", fields.TerminalStates, registry.SeverityWarning)...)
	diags = append(diags, registry.DiagStateOverlap(fields)...)

	return diags
}
