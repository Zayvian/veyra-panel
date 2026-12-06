package web

import (
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"time"

	"github.com/Zayvian/veyra-panel/internal/service"
	"github.com/Zayvian/veyra-panel/internal/store"
)

func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"bytes": humanBytes,
		"date":  formatDate,
		"ago":   formatAgo,
		"pct":   percent,

		// How an inbound's protocol is named, Xray inbounds included.
		"protoLabel": service.ProtocolLabel,

		// Form values. These differ from their display counterparts by
		// rendering "unset" as an empty field rather than a dash or a zero —
		// putting "—" in a date input silently clears the date on save.
		"datetimeval": dateTimeValue,
		"resettime":   resetTimeValue,
		"gibval":      gibValue,

		"hour": func(t time.Time) string { return t.Format("01-02 15:04") },
		"div":  func(a, b int) int { return a / b },

		// The reset-day select. days28 is 1..28 because 29-31 are listed
		// separately with the note that short months clamp — a plain "每月 31
		// 号" would be a promise February cannot keep.
		"days28":    func() []int { return daysTo28 },
		"nextreset": nextResetLabel,
		// Nodes keep their own day/hour/minute and have no ResetSchedule,
		// so they need the plain form.
		"nextresetat": nextResetAtLabel,
		"outboundip":  service.OutboundIPLabel,

		// Plans: a blank one for the create form, and the reset day in words.
		"emptyplan": func() *store.Plan { return &store.Plan{} },
		// exitform is what the exit fields need: the page's menus, and the
		// exit being edited (a service.Exit) or nil for a new one.
		"exitform": func(page map[string]any, e any) map[string]any {
			return map[string]any{
				"Exit": e, "Kinds": page["Kinds"], "Methods": page["Methods"], "Nodes": page["Nodes"],
			}
		},
		"plandesc": planResetLabel,

		// csrfField emits the hidden input that posts the CSRF token
		// back to the server. The alternative — rendering {{ .CSRFToken }}
		// directly — works for htmx (where the page reads it from a meta
		// tag) but is one more thing to remember for every form.
		"csrfField": csrfField,
	}
}

var daysTo28 = func() []int {
	d := make([]int, 28)
	for i := range d {
		d[i] = i + 1
	}
	return d
}()

// nextResetLabel is when this user's counter next goes to zero.
func nextResetLabel(u *store.User) string {
	return nextResetAtLabel(u.ResetSchedule())
}

// nextResetAtLabel is when a day/hour/minute schedule next fires.
func nextResetAtLabel(day, hour, minute int) string {
	if day < 1 {
		return ""
	}
	return service.NextScheduledResetAt(day, hour, minute, nowFunc()).Format("01-02 15:04")
}

func planResetLabel(day int) string {
	switch {
	case day == store.PlanResetOnCreation:
		return "每月按创建日"
	case day >= 31:
		return "每月最后一天"
	case day > 0:
		return fmt.Sprintf("每月 %d 号", day)
	}
	return "不重置"
}

// dateTimeValue fills a datetime-local input in server-local time.
func dateTimeValue(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Local().Format("2006-01-02T15:04")
}

func resetTimeValue(hour, minute int) string {
	hour, minute = service.ClampResetTime(hour, minute)
	return fmt.Sprintf("%02d:%02d", hour, minute)
}

// gibValue fills the traffic-limit field. Trailing zeros are trimmed so a round
// 10 GiB limit reads "10" rather than "10.00" and survives a save unchanged.
func gibValue(n int64) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimRight(strings.TrimRight(
		strconv.FormatFloat(float64(n)/(1<<30), 'f', 2, 64), "0"), ".")
}

// humanBytes renders a byte count the way an operator reads it. Binary units,
// because that is what every other tool in this space reports.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}

func formatDate(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// formatAgo is for "last seen": an exact timestamp is less useful than knowing
// whether a node checked in a moment ago or last week.
func formatAgo(t *time.Time) string {
	if t == nil {
		return "never"
	}
	d := time.Since(*t)
	switch {
	case d < 90*time.Second:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// percent of a limit; a zero limit means unlimited, which has no percentage.
func percent(used, limit int64) string {
	if limit <= 0 {
		return ""
	}
	p := float64(used) / float64(limit) * 100
	if p > 100 {
		p = 100
	}
	return fmt.Sprintf("%.0f%%", p)
}
