package api

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/yeixio/air-mixer/internal/protocols"
	"github.com/yeixio/air-mixer/internal/router"
)

// Build a fresh snapshot per scrape so removed routes and old adapter states
// disappear without keeping a second set of counters.
func (a *API) metrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = io.WriteString(w, prometheusMetrics(a.svc.Routes(), a.svc.Status().Adapters, a.version))
}

// Prometheus text labels escape only backslashes, double quotes and newlines.
var metricLabel = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func prometheusMetrics(routes []router.RouteStatus, adapters []protocols.Status, version string) string {
	var b strings.Builder
	b.WriteString("# HELP air_mixer_samples_routed_total Audio samples delivered to route destinations.\n")
	b.WriteString("# TYPE air_mixer_samples_routed_total counter\n")
	// Playback names transient routes after titles or URLs. Keep those
	// out of labels and avoid creating new time series per announcement.
	for _, r := range routes {
		if r.Transient {
			continue
		}
		fmt.Fprintf(&b, "air_mixer_samples_routed_total{route_id=\"%s\",route_name=\"%s\"} %d\n",
			metricLabel.Replace(r.ID), metricLabel.Replace(r.Name), r.SamplesRouted)
	}
	b.WriteString("# HELP air_mixer_samples_dropped_total Audio samples skipped across full destination queues.\n")
	b.WriteString("# TYPE air_mixer_samples_dropped_total counter\n")
	for _, r := range routes {
		if r.Transient {
			continue
		}
		fmt.Fprintf(&b, "air_mixer_samples_dropped_total{route_id=\"%s\",route_name=\"%s\"} %d\n",
			metricLabel.Replace(r.ID), metricLabel.Replace(r.Name), r.SamplesDropped)
	}
	b.WriteString("# HELP air_mixer_adapter_state Current state of each registered adapter.\n")
	b.WriteString("# TYPE air_mixer_adapter_state gauge\n")
	for _, a := range adapters {
		fmt.Fprintf(&b, "air_mixer_adapter_state{id=\"%s\",protocol=\"%s\",kind=\"%s\",state=\"%s\"} 1\n",
			metricLabel.Replace(a.ID), metricLabel.Replace(a.Protocol), metricLabel.Replace(a.Kind), metricLabel.Replace(a.State))
	}
	b.WriteString("# HELP air_mixer_build_info Build version of the running server.\n")
	b.WriteString("# TYPE air_mixer_build_info gauge\n")
	fmt.Fprintf(&b, "air_mixer_build_info{version=\"%s\"} 1\n", metricLabel.Replace(version))
	return b.String()
}
