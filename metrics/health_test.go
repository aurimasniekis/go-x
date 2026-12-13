package metrics_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/aurimasniekis/go-x/metrics"
	"github.com/aurimasniekis/go-x/metrics/metricstest"
)

func TestRegisterHealth(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	var mu sync.Mutex
	report := metrics.HealthReport{Status: "degraded", Checks: []metrics.HealthCheck{
		{Name: "db", Status: "ok"},
		{Name: "disk", Status: "degraded"},
		{Name: "db", Status: "failed"}, // duplicate name: ignored
	}}
	snapshot := func() metrics.HealthReport {
		mu.Lock()
		defer mu.Unlock()
		return report
	}
	if err := m.RegisterHealth(snapshot); err != nil {
		t.Fatalf("RegisterHealth: %v", err)
	}
	metricstest.Compare(t, m.Registry(), `
# HELP app_health_check_status Health check status: 1 for the current status of each check, 0 for the others.
# TYPE app_health_check_status gauge
app_health_check_status{check="db",status="degraded"} 0
app_health_check_status{check="db",status="failed"} 0
app_health_check_status{check="db",status="ok"} 1
app_health_check_status{check="disk",status="degraded"} 1
app_health_check_status{check="disk",status="failed"} 0
app_health_check_status{check="disk",status="ok"} 0
# HELP app_health_status Overall health status: 1 for the current status, 0 for the others.
# TYPE app_health_status gauge
app_health_status{status="degraded"} 1
app_health_status{status="failed"} 0
app_health_status{status="ready"} 0
app_health_status{status="starting"} 0
app_health_status{status="stopping"} 0
app_health_status{status="unknown"} 0
`, "app_health_check_status", "app_health_status")

	mu.Lock()
	report = metrics.HealthReport{Status: "bogus", Checks: []metrics.HealthCheck{{Name: "db", Status: "weird"}}}
	mu.Unlock()
	if v := metricstest.Value(t, m.Registry(), "app_health_status", "status", metrics.Other); v != 1 {
		t.Errorf("health_status{status=other} = %v, want 1", v)
	}
	if v := metricstest.Value(t, m.Registry(), "app_health_check_status", "check", "db", "status", metrics.Other); v != 1 {
		t.Errorf("health_check_status{check=db,status=other} = %v, want 1", v)
	}
	if metricstest.Exists(t, m.Registry(), "app_health_check_status", "check", "disk") {
		t.Error("check missing from the snapshot is still exported")
	}

	err := m.RegisterHealth(snapshot)
	if _, ok := errors.AsType[prometheus.AlreadyRegisteredError](err); !ok {
		t.Errorf("second RegisterHealth = %v, want AlreadyRegisteredError", err)
	}
	if err := m.RegisterHealth(nil); err != nil {
		t.Errorf("RegisterHealth(nil) = %v", err)
	}
}
