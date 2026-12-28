package telemetry

import (
	"context"
	"strings"
	"time"
)

// SetupTitle is the title of the work item that makes an app report
// telemetry. An open item with it is that work under way.
const SetupTitle = "Set up telemetry"

// setupParts say what the app must report for each kind.
var setupParts = map[string]string{
	KindHTTP: "**HTTP requests:** a server span for every request the app serves, with `http.request.method`, `http.response.status_code` and `http.route`. The route is the pattern (`/orders/{id}`), never the actual path, or every address becomes a route of its own. Leave out static files and health checks.",
	KindDB:   "**Database queries:** a client span for every query, with `db.system.name` and the statement in `db.query.text`, without its parameters' values. Skip this when the app has no database.",
	KindEvent: "**Business events:** a log record with an event name for the few things that tell how the product is used (something was created, started, finished or failed), named `thing.happened`. " +
		"Choose them from the vision and the code; attributes are ids, types and counts.",
	KindCrash: "**Crashes:** every exception the app catches, and those nothing catches, as an exception on the current span, or outside one as a log record with `exception.type`, `exception.message` and `exception.stacktrace`.",
}

// SetupTask is the description of the work item: what the app must report
// for the project's kept kinds, of which seen have arrived already.
func SetupTask(keep, seen map[string]bool) string {
	var b strings.Builder
	b.WriteString("Make the app report to Shipwerk over OpenTelemetry, so people and agents see how it runs.\n\n## What to report\n\n")
	for _, k := range Kinds {
		if !keep[k] {
			continue
		}
		b.WriteString("- " + setupParts[k])
		if seen[k] {
			b.WriteString(" *This already arrives: keep it working.*")
		}
		b.WriteString("\n")
	}
	b.WriteString(`
## How

- Look first at what the code already has. Telemetry code that exists but doesn't deliver is to be fixed, not written a second time.
- Use the OpenTelemetry SDK for the app's language, exporting traces and logs over OTLP/HTTP. Keep its packages at versions that belong together: with mixed versions the SDK and the code that reports can miss each other without any error.
- Shipwerk's deployments already set the standard ` + "`OTEL_*`" + ` variables (endpoint, token, service name, version, environment). Read the configuration from them and put no address or token in the code. With none set, export nothing, so tests and local runs need no collector.
- Start the SDK before the code it instruments is loaded, and flush it when the app shuts down.
- Reporting never changes what the app does, never throws and never blocks a request.
- Keep personal data and secrets out of names, attributes and messages.

## Done when

- An automated test starts the SDK from the ` + "`OTEL_*`" + ` variables against a small HTTP receiver of its own and checks that a report of each kind above **arrives there**. Tests with in-memory exporters alone aren't enough: they pass even when nothing leaves the app.
- After the next deployment to production, the kinds above show on the project's Telemetry page.
`)
	return b.String()
}

// SeenKinds tells which kinds the project has reported since since.
func (d *DB) SeenKinds(ctx context.Context, projectID int64, since time.Time) (map[string]bool, error) {
	seen := map[string]bool{}
	for _, k := range Kinds { // each a look in the (project, kind, minute) index
		var ok bool
		if err := d.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rollups WHERE project_id = ? AND kind = ? AND minute >= ?)`,
			projectID, k, since.Unix()/60).Scan(&ok); err != nil {
			return nil, err
		}
		if ok {
			seen[k] = true
		}
	}
	return seen, nil
}
