package deploy

import (
	"context"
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
// token if it has none; nil when Shipwerk has no URL the target's apps
// reach.
func (d *Deployer) telemetryEnv(ctx context.Context, t store.DeployTarget, ver string, actorID int64) ([]string, error) {
	base := d.TelemetryURL
	if t.Local() && d.LocalTelemetryURL != "" {
		base = d.LocalTelemetryURL
	}
	if base == "" {
		return nil, nil
	}
	token, err := d.Store.EnsureTelemetryToken(ctx, t.ProjectID, actorID)
	if err != nil {
		return nil, err
	}
	return TelemetryEnv(base, token, t.RepoName, t.Env, ver), nil
}

// attrValue percent-encodes what would break OTEL_RESOURCE_ATTRIBUTES'
// key=value,key=value list.
func attrValue(s string) string {
	return strings.NewReplacer("%", "%25", ",", "%2C", "=", "%3D", " ", "%20").Replace(s)
}
