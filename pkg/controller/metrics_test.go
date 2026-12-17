package controller

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	udsv1alpha1 "github.com/celttechie/uds-vm-operator/pkg/apis/uds/v1alpha1"
)

func TestMetricsRegistration(t *testing.T) {
	// Prime each vector metric so Gather() emits its MetricFamily.
	RecordComplianceMetrics("reg-vm", "default", true, true, true, true)
	RecordChecksumVerification("upload", "verified")
	RecordReconcileDuration("success", 0.015)
	RecordPhaseMetrics("reg-vm", "default", "Ready")
	RecordStorageMetrics("reg-vm", "default", 10*1024*1024, 11*1024*1024)
	RecordPoolMetrics("reg-pool", "default", 2, 2, 2, 2, 0)
	ReconcileTotal.WithLabelValues("success").Inc()

	families, err := crmetrics.Registry.Gather()
	if err != nil {
		t.Fatalf("failed to gather controller-runtime metrics: %v", err)
	}

	found := make(map[string]dto.MetricType, len(families))
	for _, mf := range families {
		found[mf.GetName()] = mf.GetType()
	}

	expected := map[string]dto.MetricType{
		"uds_vm_compliance_verified":          dto.MetricType_GAUGE,
		"uds_vm_compliance_checks_total":      dto.MetricType_COUNTER,
		"uds_vm_checksum_verifications_total": dto.MetricType_COUNTER,
		"uds_vm_reconcile_duration_seconds":   dto.MetricType_HISTOGRAM,
		"uds_vm_reconcile_total":              dto.MetricType_COUNTER,
		"uds_vm_storage_overhead_ratio":       dto.MetricType_GAUGE,
		"uds_vm_phase_status":                 dto.MetricType_GAUGE,
		"uds_vm_pool_replicas":                dto.MetricType_GAUGE,
	}

	for name, wantType := range expected {
		gotType, ok := found[name]
		if !ok {
			t.Errorf("expected metric %q to be registered in controller-runtime registry", name)
			continue
		}
		if gotType != wantType {
			t.Errorf("metric %q type = %v, want %v", name, gotType, wantType)
		}
	}
}

func TestReconcileStateTransitionsAndTelemetry(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = udsv1alpha1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
	_ = networkingv1.AddToScheme(scheme)

	vm := getSampleUDSVM()
	vm.Name = "telemetry-transition-vm"
	vm.Namespace = "telemetry-ns"

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&udsv1alpha1.UDSVirtualMachine{}).
		WithObjects(vm).
		Build()

	r := &Reconciler{
		Client:       fakeClient,
		Scheme:       scheme,
		ReconcilerID: "controller-go",
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: vm.Name, Namespace: vm.Namespace}}

	// Capture baseline counters (metrics registry is process-global).
	baseSuccess := testutil.ToFloat64(ReconcileTotal.WithLabelValues("success"))
	baseError := testutil.ToFloat64(ReconcileTotal.WithLabelValues("error"))
	baseSI7Pass := testutil.ToFloat64(ComplianceChecksTotal.WithLabelValues("SI-7", "pass"))
	baseSI7Fail := testutil.ToFloat64(ComplianceChecksTotal.WithLabelValues("SI-7", "fail"))
	baseChecksumPending := testutil.ToFloat64(ChecksumVerificationsTotal.WithLabelValues("upload", "pending"))
	baseChecksumFailed := testutil.ToFloat64(ChecksumVerificationsTotal.WithLabelValues("upload", "failed"))
	baseChecksumVerified := testutil.ToFloat64(ChecksumVerificationsTotal.WithLabelValues("upload", "verified"))
	baseDurationSuccess := histogramSampleCount(t, "uds_vm_reconcile_duration_seconds", "result", "success")

	// Transition 1: Initial creation -> DataVolume created without status yet -> Pending
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile 1 failed: %v", err)
	}
	var updatedVM udsv1alpha1.UDSVirtualMachine
	if err := fakeClient.Get(context.Background(), req.NamespacedName, &updatedVM); err != nil {
		t.Fatalf("get VM after reconcile 1 failed: %v", err)
	}
	if updatedVM.Status.Phase != "Pending" {
		t.Errorf("reconcile 1 phase = %q, want Pending", updatedVM.Status.Phase)
	}
	if got := testutil.ToFloat64(PhaseStatus.WithLabelValues(vm.Name, vm.Namespace, "Pending")); got != 1.0 {
		t.Errorf("expected Pending phase gauge = 1, got %v", got)
	}
	if got := testutil.ToFloat64(ChecksumVerificationsTotal.WithLabelValues("upload", "pending")); got != baseChecksumPending+1 {
		t.Errorf("expected checksum pending counter +1, got delta %v", got-baseChecksumPending)
	}
	if got := testutil.ToFloat64(ComplianceChecksTotal.WithLabelValues("SI-7", "fail")); got != baseSI7Fail+1 {
		t.Errorf("expected SI-7 fail counter +1, got delta %v", got-baseSI7Fail)
	}

	// Transition 2: DataVolume reports ChecksumError -> IntegrityError
	dv := &unstructured.Unstructured{}
	dv.SetAPIVersion("cdi.kubevirt.io/v1beta1")
	dv.SetKind("DataVolume")
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: vm.Name + "-dv", Namespace: vm.Namespace}, dv); err != nil {
		t.Fatalf("get DataVolume failed: %v", err)
	}
	dv.Object["status"] = map[string]interface{}{
		"phase": "ImportInProgress",
		"conditions": []interface{}{
			map[string]interface{}{
				"type":    "Running",
				"status":  "False",
				"reason":  "ChecksumError",
				"message": "SHA-256 digest mismatch",
			},
		},
	}
	if err := fakeClient.Update(context.Background(), dv); err != nil {
		t.Fatalf("update DataVolume to ChecksumError failed: %v", err)
	}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile 2 failed: %v", err)
	}
	if err := fakeClient.Get(context.Background(), req.NamespacedName, &updatedVM); err != nil {
		t.Fatalf("get VM after reconcile 2 failed: %v", err)
	}
	if updatedVM.Status.Phase != "IntegrityError" {
		t.Errorf("reconcile 2 phase = %q, want IntegrityError", updatedVM.Status.Phase)
	}
	if got := testutil.ToFloat64(PhaseStatus.WithLabelValues(vm.Name, vm.Namespace, "IntegrityError")); got != 1.0 {
		t.Errorf("expected IntegrityError phase gauge = 1, got %v", got)
	}
	if got := testutil.ToFloat64(PhaseStatus.WithLabelValues(vm.Name, vm.Namespace, "Pending")); got != 0.0 {
		t.Errorf("expected Pending phase gauge = 0 after transition, got %v", got)
	}
	if got := testutil.ToFloat64(ChecksumVerificationsTotal.WithLabelValues("upload", "failed")); got != baseChecksumFailed+1 {
		t.Errorf("expected checksum failed counter +1, got delta %v", got-baseChecksumFailed)
	}

	// Transition 3: DataVolume Succeeded -> Ready + SI-7 verified
	dv.Object["status"] = map[string]interface{}{
		"phase":      "Succeeded",
		"conditions": []interface{}{},
	}
	if err := fakeClient.Update(context.Background(), dv); err != nil {
		t.Fatalf("update DataVolume to Succeeded failed: %v", err)
	}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile 3 failed: %v", err)
	}
	if err := fakeClient.Get(context.Background(), req.NamespacedName, &updatedVM); err != nil {
		t.Fatalf("get VM after reconcile 3 failed: %v", err)
	}
	if updatedVM.Status.Phase != "Ready" {
		t.Errorf("reconcile 3 phase = %q, want Ready", updatedVM.Status.Phase)
	}
	if !updatedVM.Status.Compliance.ChecksumVerified {
		t.Errorf("expected ChecksumVerified=true in Ready phase")
	}
	if got := testutil.ToFloat64(PhaseStatus.WithLabelValues(vm.Name, vm.Namespace, "Ready")); got != 1.0 {
		t.Errorf("expected Ready phase gauge = 1, got %v", got)
	}
	if got := testutil.ToFloat64(PhaseStatus.WithLabelValues(vm.Name, vm.Namespace, "IntegrityError")); got != 0.0 {
		t.Errorf("expected IntegrityError phase gauge = 0 after recovery, got %v", got)
	}
	if got := testutil.ToFloat64(ChecksumVerificationsTotal.WithLabelValues("upload", "verified")); got != baseChecksumVerified+1 {
		t.Errorf("expected checksum verified counter +1, got delta %v", got-baseChecksumVerified)
	}
	if got := testutil.ToFloat64(ComplianceChecksTotal.WithLabelValues("SI-7", "pass")); got != baseSI7Pass+1 {
		t.Errorf("expected SI-7 pass counter +1, got delta %v", got-baseSI7Pass)
	}
	if got := testutil.ToFloat64(ReconcileTotal.WithLabelValues("success")); got != baseSuccess+3 {
		t.Errorf("expected success reconcile total +3, got delta %v", got-baseSuccess)
	}
	if got := histogramSampleCount(t, "uds_vm_reconcile_duration_seconds", "result", "success"); got != baseDurationSuccess+3 {
		t.Errorf("expected reconcile duration success sample count +3, got delta %d", got-baseDurationSuccess)
	}

	// Transition 4: Invalid dataDisk size triggers error path and error latency/counter metrics
	badVM := &udsv1alpha1.UDSVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "telemetry-error-vm",
			Namespace: "telemetry-ns",
		},
		Spec: udsv1alpha1.UDSVirtualMachineSpec{
			Disk: udsv1alpha1.DiskSpec{
				SourceType:       "upload",
				VirtualSizeBytes: 10 * 1024 * 1024,
			},
			DataDisks: []udsv1alpha1.DataDiskSpec{
				{Name: "broken", Size: "not-a-size"},
			},
		},
	}
	if err := fakeClient.Create(context.Background(), badVM); err != nil {
		t.Fatalf("create badVM failed: %v", err)
	}
	baseDurationErr := histogramSampleCount(t, "uds_vm_reconcile_duration_seconds", "result", "error")
	if _, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: badVM.Name, Namespace: badVM.Namespace},
	}); err == nil {
		t.Fatal("expected reconcile error for invalid dataDisk size, got nil")
	}
	if got := testutil.ToFloat64(ReconcileTotal.WithLabelValues("error")); got != baseError+1 {
		t.Errorf("expected error reconcile total +1, got delta %v", got-baseError)
	}
	if got := histogramSampleCount(t, "uds_vm_reconcile_duration_seconds", "result", "error"); got != baseDurationErr+1 {
		t.Errorf("expected reconcile duration error sample count +1, got delta %d", got-baseDurationErr)
	}
}

func histogramSampleCount(t *testing.T, metricName, labelKey, labelVal string) uint64 {
	t.Helper()
	families, err := crmetrics.Registry.Gather()
	if err != nil {
		t.Fatalf("gather metrics failed: %v", err)
	}
	for _, mf := range families {
		if mf.GetName() != metricName {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == labelKey && lp.GetValue() == labelVal {
					return m.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	return 0
}
