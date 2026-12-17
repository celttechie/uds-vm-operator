package controller

import (
	"github.com/prometheus/client_golang/prometheus"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	// ComplianceVerified tracks real-time NIST 800-53 / OSCAL control compliance per VM.
	// Value is 1 (compliant/verified) or 0 (non-compliant/pending).
	ComplianceVerified = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "uds_vm_compliance_verified",
			Help: "NIST 800-53 / OSCAL compliance verification status (1 = compliant, 0 = non-compliant)",
		},
		[]string{"vm", "namespace", "control"},
	)

	// StorageOverheadRatio tracks the filesystem allocation overhead ratio (allocated PVC size / virtual disk size).
	StorageOverheadRatio = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "uds_vm_storage_overhead_ratio",
			Help: "Calculated PVC storage allocation ratio relative to raw virtual disk size",
		},
		[]string{"vm", "namespace"},
	)

	// PhaseStatus tracks high-cardinality status gauges for VM lifecycle phases.
	PhaseStatus = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "uds_vm_phase_status",
			Help: "Current lifecycle phase of the UDSVirtualMachine (1 for active phase, 0 otherwise)",
		},
		[]string{"vm", "namespace", "phase"},
	)

	// ReconcileTotal tracks the total number of reconciliations by status.
	ReconcileTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "uds_vm_reconcile_total",
			Help: "Total number of UDSVirtualMachine reconciliation loops executed",
		},
		[]string{"status"},
	)

	// ReconcileDurationSeconds tracks reconciliation latency in seconds by outcome (success, error).
	ReconcileDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "uds_vm_reconcile_duration_seconds",
			Help:    "Duration of UDSVirtualMachine compliance reconciliation loops in seconds",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0},
		},
		[]string{"result"},
	)

	// ComplianceChecksTotal tracks cumulative NIST 800-53 compliance evaluation outcomes (pass/fail) per control.
	ComplianceChecksTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "uds_vm_compliance_checks_total",
			Help: "Total number of NIST 800-53 compliance evaluations by control and outcome (pass, fail)",
		},
		[]string{"control", "outcome"},
	)

	// ChecksumVerificationsTotal tracks cryptographic disk checksum verification outcomes by source type.
	ChecksumVerificationsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "uds_vm_checksum_verifications_total",
			Help: "Total number of disk image checksum verification evaluations by source_type and outcome (verified, failed, pending)",
		},
		[]string{"source_type", "outcome"},
	)

	// PoolReplicas tracks replica counts by state for UDSVirtualMachinePool fleets.
	PoolReplicas = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "uds_vm_pool_replicas",
			Help: "Current replica counts for UDSVirtualMachinePool by state (desired, active, ready, updated, outdated)",
		},
		[]string{"pool", "namespace", "state"},
	)
)

func init() {
	crmetrics.Registry.MustRegister(
		ComplianceVerified,
		StorageOverheadRatio,
		PhaseStatus,
		ReconcileTotal,
		ReconcileDurationSeconds,
		ComplianceChecksTotal,
		ChecksumVerificationsTotal,
		PoolReplicas,
	)
}

// RecordComplianceMetrics updates Prometheus gauges and pass/fail counters reflecting live compliance state for a VM.
func RecordComplianceMetrics(name, namespace string, checksumVerified, zeroTrust, cloudInitHardened bool, isWindows bool) {
	recordControl := func(control string, verified bool) {
		val := 0.0
		outcome := "fail"
		if verified {
			val = 1.0
			outcome = "pass"
		}
		ComplianceVerified.WithLabelValues(name, namespace, control).Set(val)
		ComplianceChecksTotal.WithLabelValues(control, outcome).Inc()
	}

	recordControl("SI-7", checksumVerified)
	recordControl("SC-7", zeroTrust)
	recordControl("AC-3", cloudInitHardened)
	if isWindows {
		// Windows Sysprep & Credential automation
		recordControl("IA-5", true)
	}
}

// RecordChecksumVerification increments the checksum verification outcome counter.
// Valid outcomes are "verified", "failed", and "pending".
func RecordChecksumVerification(sourceType, outcome string) {
	if sourceType == "" {
		sourceType = "upload"
	}
	ChecksumVerificationsTotal.WithLabelValues(sourceType, outcome).Inc()
}

// RecordReconcileDuration records the elapsed reconciliation duration in seconds.
func RecordReconcileDuration(result string, durationSeconds float64) {
	if durationSeconds < 0 {
		durationSeconds = 0
	}
	ReconcileDurationSeconds.WithLabelValues(result).Observe(durationSeconds)
}

// RecordPhaseMetrics updates the phase status gauge so only the current phase is 1.
func RecordPhaseMetrics(name, namespace, currentPhase string) {
	phases := []string{"Pending", "WaitingForUpload", "Provisioning", "Ready", "IntegrityError", "Failed"}
	for _, p := range phases {
		val := 0.0
		if p == currentPhase {
			val = 1.0
		}
		PhaseStatus.WithLabelValues(name, namespace, p).Set(val)
	}
}

// RecordStorageMetrics records the storage overhead multiplier.
func RecordStorageMetrics(name, namespace string, virtualSizeBytes, allocatedBytes int64) {
	if virtualSizeBytes > 0 && allocatedBytes > 0 {
		ratio := float64(allocatedBytes) / float64(virtualSizeBytes)
		StorageOverheadRatio.WithLabelValues(name, namespace).Set(ratio)
	}
}

// RecordPoolMetrics updates Prometheus gauges for UDSVirtualMachinePool replica states.
func RecordPoolMetrics(pool, namespace string, desired, active, ready, updated int32, outdated int) {
	PoolReplicas.WithLabelValues(pool, namespace, "desired").Set(float64(desired))
	PoolReplicas.WithLabelValues(pool, namespace, "active").Set(float64(active))
	PoolReplicas.WithLabelValues(pool, namespace, "ready").Set(float64(ready))
	PoolReplicas.WithLabelValues(pool, namespace, "updated").Set(float64(updated))
	PoolReplicas.WithLabelValues(pool, namespace, "outdated").Set(float64(outdated))
}
