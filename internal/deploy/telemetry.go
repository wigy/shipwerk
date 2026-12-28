package deploy

import (
	"context"
	"errors"
	"strings"

	"github.com/wigy/shipwerk/internal/store"
)

// TelemetryEnv are the standard OpenTelemetry SDK variables that send an
// app's traces and logs to Shipwerk (base is Shipwerk's URL as the app
// reaches it) with the project's token, naming the build's version and
// environment. Metrics are turned off: Shipwerk doesn't store them.
func TelemetryEnv(base, token, service, env, ver string) []string {
	attrs := "deployment.environment.name=" + attrValue(env)
	if ver != "" {
		attrs = "service.version=" + attrValue(ver) + "," + attrs
	}
	return []string{
		"OTEL_EXPORTER_OTLP_ENDPOINT=" + strings.TrimRight(base, "/") + "/otlp",
		"OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf",
		"OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20" + token,
		"OTEL_SERVICE_NAME=" + service,
		"OTEL_RESOURCE_ATTRIBUTES=" + attrs,
		"OTEL_METRICS_EXPORTER=none",
	}
}

// telemetryEnv is TelemetryEnv for a deployment to t, making the project's
// token if it has none. Without settings, note says why: the project keeps
// no telemetry, or Shipwerk has no URL the target's apps reach. A project
// that keeps no business events gets no log exporter.
func (d *Deployer) telemetryEnv(ctx context.Context, t store.DeployTarget, ver string, actorID int64) (env []string, note string, err error) {
	if t.Runner() {
		return nil, "No telemetry settings: QA Runner doesn't pass them on", nil
	}
	kinds, err := d.Store.TelemetryKinds(ctx, t.ProjectID)
	if err != nil {
		return nil, "", err
	}
	if !kinds.Any() {
		return nil, "No telemetry settings: the project keeps no telemetry", nil
	}
	base := d.TelemetryURL
	if t.Local() && d.LocalTelemetryURL != "" {
		base = d.LocalTelemetryURL
	}
	if base == "" {
		return nil, "No telemetry settings: SHIPWERK_TELEMETRY_URL isn't set, so the server can't know where to send telemetry", nil
	}
	token, err := d.Store.EnsureTelemetryToken(ctx, t.ProjectID, actorID)
	if err != nil {
		return nil, "", err
	}
	env = TelemetryEnv(base, token, t.RepoName, t.Env, ver)
	if !kinds.Logs() {
		env = append(env, "OTEL_LOGS_EXPORTER=none")
	}
	return env, "", nil
}

// attrValue percent-encodes what would break OTEL_RESOURCE_ATTRIBUTES'
// key=value,key=value list.
func attrValue(s string) string {
	return strings.NewReplacer("%", "%25", ",", "%2C", "=", "%3D", " ", "%20").Replace(s)
}

// telemetryMark ends the log line of a deployment that passed the app the
// telemetry settings.
const telemetryMark = "(OTEL_* variables)"

// PassedTelemetry tells from a deployment's log whether it passed the app
// the telemetry settings.
func PassedTelemetry(log string) bool { return strings.Contains(log, telemetryMark) }

// requestsEnv tells the app in production where to send its users' requests,
// while the project takes them. Other environments get nothing: a test
// server's requests aren't work.
func (d *Deployer) requestsEnv(ctx context.Context, t store.DeployTarget) ([]string, error) {
	if t.Env != store.EnvProduction || t.Runner() {
		return nil, nil
	}
	base := d.TelemetryURL
	if t.Local() && d.LocalTelemetryURL != "" {
		base = d.LocalTelemetryURL
	}
	if base == "" {
		return nil, nil
	}
	set, err := d.Store.ProjectRequestSettings(ctx, t.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []string{"SHIPWERK_API_URL=" + strings.TrimRight(base, "/") + "/api/v1", "SHIPWERK_API_TOKEN=" + string(set.Token)}, nil
}
