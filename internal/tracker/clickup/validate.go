package clickup

import (
	"fmt"
	"strings"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/httpkit"
	"github.com/sortie-ai/sortie/internal/registry"
)

// validateConfig checks ClickUp-specific configuration and returns
// diagnostics for the validate pipeline. It makes no network calls
// and never places the api_key in a message.
func validateConfig(fields registry.TrackerConfigFields) []registry.ValidationDiag {
	var diags []registry.ValidationDiag

	if strings.TrimSpace(fields.Project) != "" && !isNumericID(strings.TrimSpace(fields.Project)) {
		diags = append(diags, registry.ValidationDiag{
			Severity: string(registry.SeverityError),
			Check:    "tracker.project.clickup_format",
			Message:  fmt.Sprintf("tracker.project %q must be the numeric ClickUp List id", fields.Project),
		})
	}

	if _, err := parseClickUpFilter(fields.QueryFilter); err != nil {
		msg := "tracker.query_filter is invalid"
		var te *domain.TrackerError
		if ok := errorAs(err, &te); ok {
			msg = te.Message
		}
		diags = append(diags, registry.ValidationDiag{
			Severity: string(registry.SeverityError),
			Check:    "tracker.query_filter.clickup",
			Message:  msg,
		})
	}

	if strings.TrimSpace(fields.Endpoint) != "" {
		if _, ok := httpkit.ParseEndpoint(fields.Endpoint); !ok {
			ep, _ := httpkit.ParseEndpoint(fields.Endpoint)
			diags = append(diags, registry.ValidationDiag{
				Severity: string(registry.SeverityError),
				Check:    "tracker.endpoint.invalid",
				Message:  fmt.Sprintf("tracker.endpoint %q must be a URL with a scheme and host", ep.Redacted),
			})
		}
	}

	diags = append(diags, registry.DiagStateLabelElements("tracker.active_states", fields.ActiveStates, registry.SeverityWarning)...)
	diags = append(diags, registry.DiagStateLabelElements("tracker.terminal_states", fields.TerminalStates, registry.SeverityWarning)...)
	diags = append(diags, registry.DiagStateOverlap(fields)...)
	return diags
}

func errorAs(err error, target **domain.TrackerError) bool {
	if err == nil {
		return false
	}
	if te, ok := err.(*domain.TrackerError); ok {
		*target = te
		return true
	}
	return false
}
