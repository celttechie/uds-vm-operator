package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const samplePrometheusMetrics = `
# HELP uds_vm_reconcile_total Total number of UDSVirtualMachine reconciliation loops executed
# TYPE uds_vm_reconcile_total counter
uds_vm_reconcile_total{status="success"} 198
uds_vm_reconcile_total{status="error"} 2
# HELP uds_vm_reconcile_duration_seconds Duration of UDSVirtualMachine compliance reconciliation loops in seconds
# TYPE uds_vm_reconcile_duration_seconds histogram
uds_vm_reconcile_duration_seconds_bucket{result="success",le="0.005"} 100
uds_vm_reconcile_duration_seconds_bucket{result="success",le="0.01"} 190
uds_vm_reconcile_duration_seconds_bucket{result="success",le="0.025"} 198
uds_vm_reconcile_duration_seconds_bucket{result="success",le="+Inf"} 198
uds_vm_reconcile_duration_seconds_sum{result="success"} 1.188
uds_vm_reconcile_duration_seconds_count{result="success"} 198
uds_vm_reconcile_duration_seconds_bucket{result="error",le="0.005"} 0
uds_vm_reconcile_duration_seconds_bucket{result="error",le="0.01"} 2
uds_vm_reconcile_duration_seconds_bucket{result="error",le="0.025"} 2
uds_vm_reconcile_duration_seconds_bucket{result="error",le="+Inf"} 2
uds_vm_reconcile_duration_seconds_sum{result="error"} 0.012
uds_vm_reconcile_duration_seconds_count{result="error"} 2
# HELP uds_vm_compliance_checks_total Total number of NIST 800-53 compliance evaluations
# TYPE uds_vm_compliance_checks_total counter
uds_vm_compliance_checks_total{control="SI-7",outcome="pass"} 195
uds_vm_compliance_checks_total{control="SI-7",outcome="fail"} 3
uds_vm_compliance_checks_total{control="SC-7",outcome="pass"} 198
# HELP uds_vm_checksum_verifications_total Total number of disk image checksum verification evaluations
# TYPE uds_vm_checksum_verifications_total counter
uds_vm_checksum_verifications_total{outcome="verified",source_type="upload"} 195
uds_vm_checksum_verifications_total{outcome="failed",source_type="upload"} 1
uds_vm_checksum_verifications_total{outcome="pending",source_type="upload"} 2
# HELP uds_vm_phase_status Current lifecycle phase of the UDSVirtualMachine
# TYPE uds_vm_phase_status gauge
uds_vm_phase_status{namespace="default",phase="Ready",vm="vm-1"} 1
uds_vm_phase_status{namespace="default",phase="WaitingForUpload",vm="vm-1"} 0
uds_vm_phase_status{namespace="default",phase="Ready",vm="vm-2"} 1
uds_vm_phase_status{namespace="default",phase="IntegrityError",vm="vm-3"} 1
`

func TestParsePrometheusTelemetry(t *testing.T) {
	telemetry, err := ParsePrometheusTelemetry(strings.NewReader(samplePrometheusMetrics))
	if err != nil {
		t.Fatalf("ParsePrometheusTelemetry failed: %v", err)
	}

	if telemetry.ReconcileSuccess != 198 || telemetry.ReconcileError != 2 {
		t.Errorf("unexpected reconcile totals: success=%v error=%v", telemetry.ReconcileSuccess, telemetry.ReconcileError)
	}
	if telemetry.SuccessRatePct != 99.0 {
		t.Errorf("successRatePct = %v, want 99.0", telemetry.SuccessRatePct)
	}
	if !telemetry.SLOMet {
		t.Errorf("expected SLOMet=true at 99.0%%")
	}
	if telemetry.LatencyCount != 200 {
		t.Errorf("latencyCount = %d, want 200", telemetry.LatencyCount)
	}
	if telemetry.LatencyAvgMs < 5.9 || telemetry.LatencyAvgMs > 6.1 {
		t.Errorf("latencyAvgMs = %.2f, want ~6.00", telemetry.LatencyAvgMs)
	}
	if telemetry.LatencyP95Ms <= 0 || telemetry.LatencyP95Ms > 10.0 {
		t.Errorf("latencyP95Ms = %.2f, expected in (0, 10.0]", telemetry.LatencyP95Ms)
	}
	if telemetry.ComplianceChecks["SI-7"].Pass != 195 || telemetry.ComplianceChecks["SI-7"].Fail != 3 {
		t.Errorf("unexpected SI-7 checks: %+v", telemetry.ComplianceChecks["SI-7"])
	}
	if telemetry.ChecksumOutcomes["verified"] != 195 || telemetry.ChecksumOutcomes["failed"] != 1 {
		t.Errorf("unexpected checksum outcomes: %+v", telemetry.ChecksumOutcomes)
	}
	if telemetry.ActivePhases["Ready"] != 2 || telemetry.ActivePhases["IntegrityError"] != 1 {
		t.Errorf("unexpected active phases: %+v", telemetry.ActivePhases)
	}
}

func TestParsePrometheusTelemetry_SLOBreach(t *testing.T) {
	input := `
uds_vm_reconcile_total{status="success"} 90
uds_vm_reconcile_total{status="error"} 10
`
	telemetry, err := ParsePrometheusTelemetry(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if telemetry.SLOMet {
		t.Errorf("expected SLOMet=false at 90%% success rate")
	}
	var buf bytes.Buffer
	if err := FormatOperatorTelemetry(&buf, telemetry); err != nil {
		t.Fatalf("FormatOperatorTelemetry failed: %v", err)
	}
	if !strings.Contains(buf.String(), "BREACH") {
		t.Errorf("expected BREACH in formatted output, got:\n%s", buf.String())
	}
}

func TestFetchOperatorTelemetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/readyz":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		case "/metrics":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(samplePrometheusMetrics))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	telemetry, err := FetchOperatorTelemetry(context.Background(), srv.Client(), srv.URL+"/readyz", srv.URL+"/metrics")
	if err != nil {
		t.Fatalf("FetchOperatorTelemetry failed: %v", err)
	}
	if !telemetry.Healthy {
		t.Errorf("expected Healthy=true, got false (%s)", telemetry.HealthStatus)
	}

	var buf bytes.Buffer
	if err := FormatOperatorTelemetry(&buf, telemetry); err != nil {
		t.Fatalf("FormatOperatorTelemetry failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"ready (HTTP 200)", "198 success / 2 error", "SI-7", "verified", "Ready"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected formatted output to contain %q, got:\n%s", want, out)
		}
	}
}
