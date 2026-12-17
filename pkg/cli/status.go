package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
)

const (
	DefaultMetricsURL = "http://127.0.0.1:8080/metrics"
	DefaultHealthURL  = "http://127.0.0.1:8081/readyz"
	ReconcileSLOTarget = 99.0
)

// ComplianceOutcomeCounts tracks pass/fail evaluation totals for a NIST control.
type ComplianceOutcomeCounts struct {
	Pass float64 `json:"pass"`
	Fail float64 `json:"fail"`
}

// OperatorTelemetry summarizes live operator health, reconciliation SLOs, and compliance telemetry.
type OperatorTelemetry struct {
	Healthy          bool                               `json:"healthy"`
	HealthStatus     string                             `json:"healthStatus"`
	HealthURL        string                             `json:"healthUrl"`
	MetricsURL       string                             `json:"metricsUrl"`
	ReconcileSuccess float64                            `json:"reconcileSuccess"`
	ReconcileError   float64                            `json:"reconcileError"`
	SuccessRatePct   float64                            `json:"successRatePct"`
	SLOMet           bool                               `json:"sloMet"`
	LatencyCount     uint64                             `json:"latencyCount"`
	LatencyAvgMs     float64                            `json:"latencyAvgMs"`
	LatencyP95Ms     float64                            `json:"latencyP95Ms"`
	ComplianceChecks map[string]ComplianceOutcomeCounts `json:"complianceChecks"`
	ChecksumOutcomes map[string]float64                 `json:"checksumOutcomes"`
	ActivePhases     map[string]int                     `json:"activePhases"`
}

type histogramBucket struct {
	upperBound float64
	count      float64
}

// FetchOperatorTelemetry queries the operator readiness probe and Prometheus /metrics endpoint.
func FetchOperatorTelemetry(ctx context.Context, client *http.Client, healthURL, metricsURL string) (*OperatorTelemetry, error) {
	if client == nil {
		client = http.DefaultClient
	}
	if healthURL == "" {
		healthURL = DefaultHealthURL
	}
	if metricsURL == "" {
		metricsURL = DefaultMetricsURL
	}

	healthy := false
	healthStatus := "unreachable"

	healthReq, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid health URL %q: %w", healthURL, err)
	}
	if resp, reqErr := client.Do(healthReq); reqErr != nil {
		healthStatus = fmt.Sprintf("unreachable (%v)", reqErr)
	} else {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			healthy = true
			healthStatus = fmt.Sprintf("ready (HTTP %d)", resp.StatusCode)
		} else {
			healthStatus = fmt.Sprintf("unhealthy (HTTP %d)", resp.StatusCode)
		}
	}

	metricsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, metricsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid metrics URL %q: %w", metricsURL, err)
	}
	metricsResp, err := client.Do(metricsReq)
	if err != nil {
		return nil, fmt.Errorf("failed to query operator metrics at %s: %w", metricsURL, err)
	}
	defer metricsResp.Body.Close()

	if metricsResp.StatusCode < 200 || metricsResp.StatusCode >= 300 {
		return nil, fmt.Errorf("operator metrics endpoint %s returned HTTP %d", metricsURL, metricsResp.StatusCode)
	}

	telemetry, err := ParsePrometheusTelemetry(metricsResp.Body)
	if err != nil {
		return nil, err
	}
	telemetry.Healthy = healthy
	telemetry.HealthStatus = healthStatus
	telemetry.HealthURL = healthURL
	telemetry.MetricsURL = metricsURL
	return telemetry, nil
}

// ParsePrometheusTelemetry parses Prometheus text exposition format into OperatorTelemetry.
func ParsePrometheusTelemetry(r io.Reader) (*OperatorTelemetry, error) {
	t := &OperatorTelemetry{
		ComplianceChecks: make(map[string]ComplianceOutcomeCounts),
		ChecksumOutcomes: make(map[string]float64),
		ActivePhases:     make(map[string]int),
	}

	var latencySum float64
	var latencyCount float64
	bucketTotals := make(map[float64]float64)

	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		name, labels, val, ok := parsePrometheusSampleLine(line)
		if !ok {
			continue
		}

		switch name {
		case "uds_vm_reconcile_total":
			switch labels["status"] {
			case "success":
				t.ReconcileSuccess += val
			case "error":
				t.ReconcileError += val
			}

		case "uds_vm_reconcile_duration_seconds_sum":
			latencySum += val

		case "uds_vm_reconcile_duration_seconds_count":
			latencyCount += val

		case "uds_vm_reconcile_duration_seconds_bucket":
			leStr := labels["le"]
			if leStr == "+Inf" {
				bucketTotals[math.Inf(1)] += val
			} else if bound, err := strconv.ParseFloat(leStr, 64); err == nil {
				bucketTotals[bound] += val
			}

		case "uds_vm_compliance_checks_total":
			control := labels["control"]
			outcome := labels["outcome"]
			if control != "" {
				counts := t.ComplianceChecks[control]
				switch outcome {
				case "pass":
					counts.Pass += val
				case "fail":
					counts.Fail += val
				}
				t.ComplianceChecks[control] = counts
			}

		case "uds_vm_checksum_verifications_total":
			outcome := labels["outcome"]
			if outcome != "" {
				t.ChecksumOutcomes[outcome] += val
			}

		case "uds_vm_phase_status":
			phase := labels["phase"]
			if phase != "" && val >= 0.5 {
				t.ActivePhases[phase]++
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("failed reading metrics stream: %w", err)
	}

	totalReconciles := t.ReconcileSuccess + t.ReconcileError
	if totalReconciles > 0 {
		t.SuccessRatePct = (t.ReconcileSuccess / totalReconciles) * 100.0
	} else {
		t.SuccessRatePct = 100.0
	}
	t.SLOMet = t.SuccessRatePct >= ReconcileSLOTarget

	t.LatencyCount = uint64(latencyCount)
	if latencyCount > 0 {
		t.LatencyAvgMs = (latencySum / latencyCount) * 1000.0
		t.LatencyP95Ms = estimateQuantileMs(bucketTotals, 0.95)
	}

	return t, nil
}

// FormatOperatorTelemetry renders a human-readable operator health and SLO summary.
func FormatOperatorTelemetry(w io.Writer, t *OperatorTelemetry) error {
	fmt.Fprintln(w, "==================================================================")
	fmt.Fprintln(w, "       UDS VM OPERATOR RECONCILIATION STATUS & SLO TELEMETRY      ")
	fmt.Fprintln(w, "==================================================================")
	fmt.Fprintf(w, "Readiness Probe:     %s (%s)\n", t.HealthStatus, t.HealthURL)
	fmt.Fprintf(w, "Metrics Endpoint:    %s\n", t.MetricsURL)

	sloStatus := "PASS"
	if !t.SLOMet {
		sloStatus = "BREACH"
	}
	fmt.Fprintf(w, "Reconcile Totals:    %.0f success / %.0f error (%.2f%% success, SLO >= %.1f%%: %s)\n",
		t.ReconcileSuccess, t.ReconcileError, t.SuccessRatePct, ReconcileSLOTarget, sloStatus)
	fmt.Fprintf(w, "Reconcile Latency:   %d samples | avg %.2f ms | p95 %.2f ms\n",
		t.LatencyCount, t.LatencyAvgMs, t.LatencyP95Ms)

	if len(t.ComplianceChecks) > 0 {
		fmt.Fprintln(w, "\nNIST 800-53 Compliance Evaluations:")
		tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
		fmt.Fprintln(tw, "CONTROL\tPASS\tFAIL")
		controls := make([]string, 0, len(t.ComplianceChecks))
		for c := range t.ComplianceChecks {
			controls = append(controls, c)
		}
		sort.Strings(controls)
		for _, c := range controls {
			cnt := t.ComplianceChecks[c]
			fmt.Fprintf(tw, "%s\t%.0f\t%.0f\n", c, cnt.Pass, cnt.Fail)
		}
		_ = tw.Flush()
	}

	if len(t.ChecksumOutcomes) > 0 {
		fmt.Fprintln(w, "\nChecksum Verification Outcomes (SI-7):")
		tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
		fmt.Fprintln(tw, "OUTCOME\tCOUNT")
		outcomes := make([]string, 0, len(t.ChecksumOutcomes))
		for o := range t.ChecksumOutcomes {
			outcomes = append(outcomes, o)
		}
		sort.Strings(outcomes)
		for _, o := range outcomes {
			fmt.Fprintf(tw, "%s\t%.0f\n", o, t.ChecksumOutcomes[o])
		}
		_ = tw.Flush()
	}

	if len(t.ActivePhases) > 0 {
		fmt.Fprintln(w, "\nActive VM Lifecycle Phases:")
		tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
		fmt.Fprintln(tw, "PHASE\tVMS")
		phases := make([]string, 0, len(t.ActivePhases))
		for p := range t.ActivePhases {
			phases = append(phases, p)
		}
		sort.Strings(phases)
		for _, p := range phases {
			fmt.Fprintf(tw, "%s\t%d\n", p, t.ActivePhases[p])
		}
		_ = tw.Flush()
	}

	fmt.Fprintln(w, "==================================================================")
	return nil
}

func parsePrometheusSampleLine(line string) (string, map[string]string, float64, bool) {
	labels := make(map[string]string)

	var metricPart, valuePart string
	if openIdx := strings.IndexByte(line, '{'); openIdx != -1 {
		closeIdx := strings.LastIndexByte(line, '}')
		if closeIdx == -1 || closeIdx < openIdx {
			return "", nil, 0, false
		}
		name := strings.TrimSpace(line[:openIdx])
		labelStr := line[openIdx+1 : closeIdx]
		rest := strings.TrimSpace(line[closeIdx+1:])
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return "", nil, 0, false
		}
		metricPart = name
		valuePart = fields[0]

		for _, pair := range splitLabelPairs(labelStr) {
			eq := strings.IndexByte(pair, '=')
			if eq <= 0 {
				continue
			}
			k := strings.TrimSpace(pair[:eq])
			v := strings.TrimSpace(pair[eq+1:])
			v = strings.Trim(v, `"`)
			labels[k] = v
		}
	} else {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return "", nil, 0, false
		}
		metricPart = fields[0]
		valuePart = fields[1]
	}

	val, err := strconv.ParseFloat(valuePart, 64)
	if err != nil {
		return "", nil, 0, false
	}
	return metricPart, labels, val, true
}

func splitLabelPairs(s string) []string {
	var parts []string
	var cur strings.Builder
	inQuotes := false
	escaped := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && inQuotes {
			escaped = true
			continue
		}
		if ch == '"' {
			inQuotes = !inQuotes
			cur.WriteByte(ch)
			continue
		}
		if ch == ',' && !inQuotes {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

func estimateQuantileMs(bucketTotals map[float64]float64, q float64) float64 {
	if len(bucketTotals) == 0 {
		return 0
	}
	buckets := make([]histogramBucket, 0, len(bucketTotals))
	for bound, count := range bucketTotals {
		buckets = append(buckets, histogramBucket{upperBound: bound, count: count})
	}
	sort.Slice(buckets, func(i, j int) bool {
		return buckets[i].upperBound < buckets[j].upperBound
	})

	total := buckets[len(buckets)-1].count
	if total <= 0 {
		return 0
	}
	rank := q * total

	prevBound := 0.0
	prevCount := 0.0
	for _, b := range buckets {
		if b.count >= rank {
			if math.IsInf(b.upperBound, 1) {
				return prevBound * 1000.0
			}
			bucketCount := b.count - prevCount
			if bucketCount <= 0 {
				return b.upperBound * 1000.0
			}
			fraction := (rank - prevCount) / bucketCount
			return (prevBound + (b.upperBound-prevBound)*fraction) * 1000.0
		}
		if !math.IsInf(b.upperBound, 1) {
			prevBound = b.upperBound
		}
		prevCount = b.count
	}
	return prevBound * 1000.0
}
