# UDS Virtual Machine Operator (`uds-vm-operator`)

[![Go Unit Tests](https://img.shields.io/badge/go%20tests-55%2F55%20passed-brightgreen.svg)](pkg/controller/reconciler_test.go)
[![Lula OSCAL](https://img.shields.io/badge/Lula%20OSCAL-100%25%20Satisfied%20(cATO)-brightgreen.svg)](compliance/oscal-component.yaml)
[![Zarf Package](https://img.shields.io/badge/zarf-v0.85%2B%20air--gap-blue.svg)](zarf.yaml)
[![Compliance](https://img.shields.io/badge/NIST%20800--53-SC--7%20%7C%20AC--3%20%7C%20SI--7%20%7C%20IA--5-blue.svg)](compliance/oscal-component.yaml)
[![Upstream CDI PR](https://img.shields.io/badge/CDI%20PR-%234340%20Under%20Review-orange.svg)](https://github.com/kubevirt/containerized-data-importer/pull/4340)
[![Roadmap](https://img.shields.io/badge/Roadmap-v0.6.0--sec%20Completed-purple.svg)](ROADMAP.md)
[![Trivy Scan](https://img.shields.io/badge/Trivy-0%20HIGH%2FCRITICAL-brightgreen.svg)](docs/security-audit-and-remediation.md)

An air-gap ready reference implementation and contribution-ready Kubernetes operator declaratively managing secure, NIST 800-53 compliant virtual machines on **KubeVirt** and **Containerized Data Importer (CDI)** within [Defense Unicorns](https://defenseunicorns.com) Unicorn Delivery Service (UDS) environments.

> 📍 **Product Roadmap:** See [ROADMAP.md](ROADMAP.md) for phased capability milestones ([v0.1.0 (Core Operator)](https://github.com/celttechie/uds-vm-operator/milestone/1) $\rightarrow$ [v0.2.0 (Windows Automation)](https://github.com/celttechie/uds-vm-operator/milestone/2) $\rightarrow$ [v0.3.0 (Go CLI & Zarf)](https://github.com/celttechie/uds-vm-operator/milestone/3) $\rightarrow$ [v0.4.0 (Observability & Continuous ATO)](https://github.com/celttechie/uds-vm-operator/milestone/4) $\rightarrow$ [v0.5.0 (Golden Images, Rolling Updates & Persistence)](docs/plan-golden-images-rolling-updates-persistence.md) $\rightarrow$ [v0.6.0-sec (Windows Factory, STIG, CVE Hardening & SLO Telemetry)](docs/security-audit-and-remediation.md)).

---

## 1. Executive Summary & Problem Statement

Deploying virtual machines across air-gapped, mission-critical edge nodes (tactical sensors, edge-compute servers, SCIF environments) introduces severe operational and security friction:

1. **Air-Gap Image Corruption & Tampering (NIST 800-53 SI-7):** Transferring gigabyte-scale VM disk images across high-side air-gaps risks silent bit rot or supply-chain tampering. Native Kubernetes PVCs do not cryptographically verify disk image digests prior to VM execution.
2. **CDI Filesystem Overhead Failures:** VM disks imported into filesystem-backed PersistentVolumes fail when PVCs are sized 1:1 with the virtual disk capacity. Filesystem structures (ext4 inodes, journal metadata, directory tables) consume 4% to 16% of raw volume capacity. When CDI's importer, uploadserver, or conversion pods attempt to stream or decompress the full virtual disk, the target PVC exhausts physical blocks prematurely, aborting with `No space left on device`.
3. **Unflattened QCOW2 External Backing Files:** In disconnected tactical environments, QCOW2 images referencing external backing chains break silently because backing paths are missing in the air-gap.
4. **Boundary Isolation & STIG Compliance (NIST 800-53 SC-7, AC-3):** KubeVirt `virt-launcher` pods default to open pod networking and insecure Cloud-Init defaults unless explicitly hardened.

`uds-vm-operator` solves this through a declarative Custom Resource Definition (`UDSVirtualMachine`, API `uds.dev/v1alpha1`) and an automated reconciliation loop that coordinates hardened storage, isolation, and workload provisioning.

---

## 2. Architecture: Two-Stage Operator Workflow

To guarantee rapid validation followed by production-grade performance, this repository implements a **Two-Stage Operator Engineering Pattern**:

```mermaid
flowchart TD
    subgraph Stage1["Phase 1: Rapid Prototyping (Python / Kopf - Archived)"]
        A[vm_prep.py CLI] -->|Inspects Image & Rejects Backing Chains| B[UDSVirtualMachine YAML]
        B -->|Reconcile Loop| C[operator_kopf.py]
        C -->|Pure Resource Builders| D["pytest Suite: 10/10 Passing (Archived)"]
    end

    subgraph Stage2["Phase 2: Production Conversion (Go / controller-runtime)"]
        E[pkg/apis/uds/v1alpha1] --> F[pkg/controller/reconciler.go]
        F -->|1:1 Parity Unit Tests| G["go test: 55/55 Passing (-race)"]
        G --> H[cmd/uds-vm-operator/main.go & cmd/uds-vmctl]
        H --> I[bin/uds-vm-operator & bin/uds-vmctl]
    end

    subgraph LiveCluster["Live K3s / KubeVirt Cluster Validation"]
        J[Live K3s Cluster] -->|Applied by Phase 1| K[reconciledBy: 'kopf-python']
        I -->|Zero-Downtime Controller Takeover| L[reconciledBy: 'controller-go']
    end

    Stage1 -.->|1:1 Algorithmic Port| Stage2
    Stage2 -.-> LiveCluster
```

1. **Stage 1 — Rapid Python `kopf` Prototype (`archive/prototype-kopf/`):**
   - Implemented with pure, deterministic resource builder functions with zero side-effects and a single level-triggered `reconcile()` loop.
   - Evaluated CRD printer columns, NIST controls, and upstream CDI PR #4340 integration against a live K3s/KubeVirt cluster.
   - Preserved in `archive/prototype-kopf/` with 10 passing `pytest` unit tests for historical reference.
2. **Stage 2 — Production Go Controller & CLI (`pkg/` and `cmd/`):**
   - Transferred 1:1 into Go using `controller-runtime` and `client-go`.
   - Verified with 55 Go unit tests across controller, pool reconciler, metrics, CLI, API types, and CLI subcommands running with data race detection (`-race`).
   - Executed live controller takeover (`reconciledBy: "kopf-python"` $\rightarrow$ `reconciledBy: "controller-go"`) with zero VM downtime.

### Go Controller Architecture

The production operator is built on Go and [`sigs.k8s.io/controller-runtime`](https://github.com/kubernetes-sigs/controller-runtime), organized into three focused layers:

| Layer | Package / Entrypoint | Responsibilities |
| :--- | :--- | :--- |
| **CRD API Types** | [`pkg/apis/uds/v1alpha1/types.go`](pkg/apis/uds/v1alpha1/types.go) | Defines `UDSVirtualMachine` (`udsvm`) and `UDSVirtualMachinePool` (`udsvmpool`) schemas (`Spec`, `DiskSpec`, `SecurityProfileSpec`, `WindowsProfileSpec`, `DataDiskSpec`, `ComplianceStatus`, and standard `metav1.Condition` status fields) plus `DeepCopy` and scheme registration. |
| **Reconcilers & Metrics** | [`pkg/controller/reconciler.go`](pkg/controller/reconciler.go), [`pool_reconciler.go`](pkg/controller/pool_reconciler.go), [`metrics.go`](pkg/controller/metrics.go) | Level-triggered controllers that reconcile child resources (`NetworkPolicy`, Cloud-Init/Sysprep `Secret`, CDI `DataVolume`, secondary `PersistentVolumeClaim`s, and KubeVirt `VirtualMachine`), compute deterministic status/conditions, and publish custom Prometheus metrics to `controller-runtime`'s global registry. |
| **Manager & CLI** | [`cmd/uds-vm-operator/main.go`](cmd/uds-vm-operator/main.go), [`cmd/uds-vmctl/main.go`](cmd/uds-vmctl/main.go) | Wires the `controller-runtime` Manager (`:8080/metrics`, `:8081/healthz`, `:8081/readyz`, optional `--leader-elect`) and provides the `uds-vmctl` operational CLI (`prep`, `power`, `inventory`, `status`). |

**Reconcile Loop (`UDSVirtualMachine`):**
1. Fetch the `UDSVirtualMachine` instance (returning cleanly on `NotFound`) and start the latency timer (`uds_vm_reconcile_duration_seconds`).
2. Reconcile **NIST SC-7** Zero-Trust `NetworkPolicy` (`<name>-netpol`) and **NIST AC-3 / IA-5** hardened Cloud-Init / Windows Sysprep `Secret` (`<name>-cloudinit`, plus dynamic admin credentials for Windows).
3. Reconcile the **NIST SI-7** CDI `DataVolume` (`<name>-dv`) with `+6%` filesystem overhead padding (or `DataSource` clone) and any secondary `dataDisks[]` PVCs (`Retain` omits `OwnerReferences`).
4. Reconcile the KubeVirt `VirtualMachine` workload spec (Linux `virtio` or Windows UEFI SecureBoot/TPM/Hyper-V/VirtIO profiles).
5. Evaluate observed `DataVolume` phase and `ChecksumError` conditions, emit Prometheus telemetry (`ComplianceVerified`, `ComplianceChecksTotal`, `ChecksumVerificationsTotal`, `PhaseStatus`, `StorageOverheadRatio`, `ReconcileTotal`), and update `.status` with `retry.RetryOnConflict`.

**Verification Workflow (`go test` & `envtest`):**
- **Fast unit & reconciler tests (`make test`):** Runs `go test -v -race ./...` using `controller-runtime`'s `fake.Client` to verify pure resource builders, full reconcile state transitions (`WaitingForUpload` $\rightarrow$ `Ready` / `IntegrityError`), pool rolling updates, Prometheus metric registration/values, and CLI behavior with zero cluster dependency.
- **API-server CRD validation (`envtest`):** Because all CRD manifests live in [`manifests/crd/`](manifests/crd/) and schemes register via `udsv1alpha1.AddToScheme`, controllers can be validated against a local `kube-apiserver` + `etcd` using `sigs.k8s.io/controller-runtime/pkg/envtest` (`CRDDirectoryPaths: []string{"manifests/crd"}`) with `setup-envtest` (`KUBEBUILDER_ASSETS`) to exercise OpenAPI schema validation and status subresource updates without a full KubeVirt cluster.

### Architecture Decision Records (ADRs)

| ADR | Decision | Status |
| :--- | :--- | :--- |
| [ADR 0001](docs/adr/0001-two-stage-kopf-to-go-operator.md) | Two-Stage Engineering Workflow (Python `kopf` Prototype $\rightarrow$ Go `controller-runtime`) | Accepted |
| [ADR 0002](docs/adr/0002-cdi-datasource-and-retained-datadisks.md) | CDI `DataSource` Fast Cloning & Decoupled Retained `dataDisks[]` | Accepted |
| [ADR 0003](docs/adr/0003-uds-vm-pool-rolling-updates.md) | `UDSVirtualMachinePool` for Zero-Downtime Rolling Fleet Updates | Accepted |
| [ADR 0004](docs/adr/0004-windows-two-stage-golden-image-factory.md) | Windows Two-Stage Golden Image Factory (`iso` $\rightarrow$ `v1` $\rightarrow$ `v2`) | Accepted |
| [ADR 0005](docs/adr/0005-windows-sysprep-provisioning-modes.md) | Windows Sysprep Provisioning Modes (`iso \| clone \| auto`) & NetBIOS Naming | Accepted |

---

## 3. NIST 800-53 Security Controls Mapping

| NIST Control | Security Domain | Operator Implementation |
| :--- | :--- | :--- |
| **SC-7** | Boundary Protection | Generates a zero-trust `NetworkPolicy` (`<name>-netpol`) restricting all ingress traffic and locking down egress strictly to CoreDNS (UDP/TCP 53). |
| **AC-3 / IA-5** | Access Control & Authenticator Management | Generates hardened Cloud-Init NoCloud `Secret` (`<name>-cloudinit`) disabling SSH password authentication (`ssh_pwauth: false`), locking root access (`disable_root: true`), and activating FIPS mode. For Windows, generates dynamic $\ge 24$-char high-entropy credentials. |
| **SI-7** | Software & Information Integrity | Integrates directly with upstream CDI PR [#4340](https://github.com/kubevirt/containerized-data-importer/pull/4340) (authored by `celttechie`, currently under review / pending upstream merge; validated in-cluster via custom CDI build) via `spec.source.upload.checksum`. Cryptographic digest (`sha256:<hex>`) is verified before disk activation. |

---

## 4. Automatic +6% Filesystem Overhead Math

### The Upstream Problem: Filesystem Overhead & Metadata Exhaustion
In KubeVirt + CDI environments, when disk images are imported or uploaded into filesystem-mode PersistentVolumes, allocating a PVC sized exactly 1:1 with the virtual disk capacity (e.g., a 10 GiB PVC for a 10 GiB raw disk) causes catastrophic provisioning failure. 

The underlying filesystem (e.g., ext4, XFS) reserves storage blocks for inodes, allocation bitmaps, directory trees, and journaling. When CDI's importer, uploadserver, or conversion pods decompress or copy the raw disk image, the target volume runs out of free blocks before the virtual disk is completely written, failing with `No space left on device`.

This operational pain point is heavily corroborated across the upstream ecosystem:
- **KubeVirt CDI Documentation (`doc/datavolumes.md`):** CDI explicitly documents that when utilizing the `storage` API with filesystem volume mode, CDI requests an inflated PVC to account for filesystem overhead (`size * (1 + overhead)`), defaulting to 5.5%–6.0%. Upstream documentation notes: *"Failing to account for file system overhead leaves insufficient space for the disk image and its filesystem metadata."*
- **Red Hat OpenShift Virtualization Storage Architecture:** Official Red Hat documentation repeatedly warns that filesystem metadata must be reserved (5.5% default): *"Failing to account for file system overhead in your storage capacity request can result in an underlying persistent volume claim (PVC) that is not large enough to accommodate your virtual machine disk."*
- **SUSE Harvester HCI Field Experience:** Harvester documentation and community issues track real-world ext4/xfs filesystem overheads ranging from 4% to 16% depending on storage backend block size, partition table alignment, and journal allocations.
- **CDI Codebase (`GetRequiredSpace`, `filesystemOverhead`):** Upstream CDI's internal sizing function `GetRequiredSpace` inflates raw virtual sizes by the configured `filesystemOverhead` factor and rounds up to prevent scratch space starvation and transfer abortion.

### The `uds-vm-operator` Sizing Formula
To eliminate out-of-space failures in disconnected environments where storage cannot be resized dynamically on the fly, `uds-vm-operator` and `uds-vmctl` enforce a deterministic sizing formula:

$$\text{PaddedMiB} = \max\left(\left\lceil \frac{\text{VirtualSizeBytes}}{1024^2} \times 1.06 \right\rceil, \left\lfloor \frac{\text{VirtualSizeBytes}}{1024^2} \right\rfloor + 1\right)$$

- **Multi-Gigabyte Disks (+6% Ceiling):** A 1024 MiB (1 GiB) disk allocates $\lceil 1024 \times 1.06 \rceil = \lceil 1085.44 \rceil = \mathbf{1086\text{ MiB}}$. A 40 GiB (40,960 MiB) disk allocates $\lceil 40960 \times 1.06 \rceil = \mathbf{43418\text{ MiB}}$.
- **Small-Scale Disks (+1 MiB Floor Guarantee):** For small virtual disks (e.g., a 10 MiB raw micro-image), $10 \times 1.06 = 10.6\text{ MiB}$. The formula guarantees a minimum $+1\text{ MiB}$ floor padding to avoid zero-byte truncation, allocating $\mathbf{11\text{ MiB}}$.

---

## 5. Air-Gap Pre-Flight Image Inspection

Validating VM disk images before they enter the cluster is critical to prevent air-gap failures. This was originally prototyped in Python (`archive/prototype-kopf/vm_prep.py`) and is now fully natively implemented in the Go CLI [`uds-vmctl prep`](#8-tactical-edge-cli-uds-vmctl):

```bash
# Production Go CLI (no Python or qemu-img dependencies required):
./bin/uds-vmctl prep images/tactical-linux-golden.raw --zarf --name tactical-sensor-vm

# Prototyping Python utility (archived for reference):
python3 archive/prototype-kopf/vm_prep.py --image /path/to/tactical-sensor.raw --name tactical-sensor-vm --format raw
```

- **Backing File Rejection:** If an operator attempts to upload a QCOW2 image with an unflattened external `backing-filename`, the CLI rejects the image immediately: `air-gap violation: QCOW2 image has external backing file ... (air-gap deployments require standalone flattened images)`.

---

## 6. Comparison: Python Kopf vs. Production Go Controller

| Feature / Metric | Phase 1: Python Kopf Prototype (Archived) | Phase 2: Production Go Operator |
| :--- | :--- | :--- |
| **Runtime & Framework** | Python 3.12 + Zalando `kopf` | Go 1.24+ + `sigs.k8s.io/controller-runtime` |
| **Binary Footprint** | Python runtime + pip dependencies (~150MB) | Single static binary (`bin/uds-vm-operator`, ~55MB) |
| **Memory Footprint** | ~75 MiB RSS | ~28 MiB RSS |
| **Startup / Reconcile Latency** | ~1.5s cold start | < 20ms startup |
| **Unit Test Execution** | `pytest`: 10 tests in ~0.74s (archived) | `go test`: 55 tests in **~1.2s** (`-race`) |
| **Concurrency / Worker Model** | Asyncio threadpool + periodic timer | Goroutine event loop with client cache & informer |
| **CRD Status Field** | `reconciledBy: "kopf-python"` | `reconciledBy: "controller-go"` |

---

## 7. Live Cluster Validation & Controller Takeover

The live demonstration was validated against a K3s + KubeVirt v1.3.1 cluster running a custom CDI build incorporating upstream PR [#4340](https://github.com/kubevirt/containerized-data-importer/pull/4340):

### 1. Initial State (Python Kopf Reconciling)
```console
$ kubectl get udsvm -o wide
NAME                 PHASE              SOURCE   PVC-SIZE   CHECKSUM-VERIFIED   ZERO-TRUST   RECONCILER    AGE
tactical-sensor-vm   WaitingForUpload   upload   11Mi       false               true         kopf-python   7s
```

### 2. Live Upload via `virtctl` & Cryptographic Verification
```console
$ virtctl image-upload dv tactical-sensor-vm-dv --no-create --image-path=/tmp/test-disk.raw --uploadproxy-url=https://10.43.24.203 --insecure
Uploading data to https://10.43.24.203
 10.00 MiB / 10.00 MiB [==================================================] 100.00% 0s
Processing completed successfully
Uploading /tmp/test-disk.raw completed successfully
```

Kopf observed `DataVolume` transition to `Succeeded` with SHA-256 integrity match:
```console
$ kubectl get udsvm -o wide
NAME                 PHASE   SOURCE   PVC-SIZE   CHECKSUM-VERIFIED   ZERO-TRUST   RECONCILER    AGE
tactical-sensor-vm   Ready   upload   11Mi       true                true         kopf-python   57s
```

### 3. Zero-Downtime Controller Takeover (Go Controller-Runtime)
The Python Kopf process was killed, and the compiled Go binary was launched:
```console
$ ./bin/uds-vm-operator --kubeconfig=/path/to/kubeconfig
INFO setup Starting UDS Virtual Machine Operator (Go controller-runtime)
INFO controllers.UDSVirtualMachine Reconciled UDSVirtualMachine {"namespace": "default", "name": "tactical-sensor-vm", "phase": "Ready", "pvc": "11Mi", "checksumVerified": true, "reconciledBy": "controller-go"}
```

The resource immediately reflects the Go operator takeover without modifying child volumes or interrupting the VM:
```console
$ kubectl get udsvm -o wide
NAME                 PHASE   SOURCE   PVC-SIZE   CHECKSUM-VERIFIED   ZERO-TRUST   RECONCILER      AGE
tactical-sensor-vm   Ready   upload   11Mi       true                true         controller-go   5m29s
```

---

## 8. Tactical Edge CLI (`uds-vmctl`)

`uds-vmctl` provides field operators and engineers with native Go tools for air-gap preparation, declarative power orchestration, and cluster telemetry without requiring external dependencies (`qemu-img` or Python):

### 1. Air-Gap Disk Inspection & Manifest Generation
Inspects RAW and QCOW2 binary headers, strictly detects and rejects unflattened external backing chains, streams SHA-256 digests, calculates deterministic `+6%` filesystem padding, and generates manifests:
```console
$ ./bin/uds-vmctl prep images/tactical-linux-golden.raw --zarf --name tactical-sensor-vm
==================================================================
        UDS AIR-GAP DISK IMAGE INSPECTION & PREPARATION          
==================================================================
File:                tactical-linux-golden.raw
Path:                images/tactical-linux-golden.raw
Format:              raw
Virtual Size:        10485760 bytes (0.01 GiB)
Actual Size:         10485760 bytes (0.01 GiB)
Required PVC Size:   11Mi (includes +6% filesystem overhead)
SHA-256 Digest:      sha256:e5b844cc57f57094ea4585e235f36c78c1cd222262bb89d53c94dcb4d6b3e55d
Air-Gap Verified:    PASSED (Standalone, 0 external backing references)
==================================================================
```

### 2. Fleet Telemetry & Inventory
```console
$ ./bin/uds-vmctl inventory
NAMESPACE  NAME                 PHASE  SOURCE  OS       PVC-SIZE  CHECKSUM-VERIFIED  ZERO-TRUST  RECONCILER     AGE
default    tactical-sensor-vm   Ready  upload  linux    11Mi      true               true        controller-go  5h30m
default    tactical-windows-vm  Ready  upload  windows  5100Mi    true               true        controller-go  4h12m
```

### 3. Declarative Power State Orchestration
Transitions `spec.runStrategy` safely between `Always` and `Halted`:
```console
$ ./bin/uds-vmctl power restart tactical-sensor-vm
UDSVirtualMachine default/tactical-sensor-vm restart initiated (runStrategy: Always)
```

### 4. Operator Health & SLO Telemetry Status
Queries the operator readiness probe (`:8081/readyz`) and Prometheus metrics (`:8080/metrics`) to summarize reconciliation success SLOs, latency (avg/p95), NIST 800-53 compliance pass/fail counts, and checksum verification outcomes:
```console
$ ./bin/uds-vmctl status --metrics-url http://127.0.0.1:8080/metrics --health-url http://127.0.0.1:8081/readyz
==================================================================
       UDS VM OPERATOR RECONCILIATION STATUS & SLO TELEMETRY      
==================================================================
Readiness Probe:     ready (HTTP 200) (http://127.0.0.1:8081/readyz)
Metrics Endpoint:    http://127.0.0.1:8080/metrics
Reconcile Totals:    42 success / 0 error (100.00% success, SLO >= 99.0%: PASS)
Reconcile Latency:   42 samples | avg 4.15 ms | p95 9.80 ms
==================================================================
```
Pass `--json` for machine-readable output or run `make operator-status`.

---

## 9. Defense Unicorns Zarf Air-Gap Packaging

The operator and pre-validated golden images are bundled into an offline, cryptographically verifiable Zarf package (`zarf.yaml`):

```bash
# Package the operator CRDs, deployment, RBAC, and Golden Image fixture
make zarf-build

# Deploy into an air-gapped or disconnected Kubernetes cluster in one command:
zarf package deploy zarf-package-uds-vm-operator-amd64-0.6.0-sec.tar.zst --confirm
```

---

## 10. Defense Unicorns Lula (OSCAL) Continuous ATO Validation

`uds-vm-operator` integrates with [Defense Unicorns Lula](https://github.com/defenseunicorns/lula) to provide machine-readable **OSCAL (Open Security Controls Assessment Language)** compliance validation against NIST SP 800-53 Rev 5 controls on live cluster resources:

```bash
# Run automated Lula OSCAL validation against live Kubernetes child objects:
make lula-validate
```

```console
$ lula validate -f compliance/oscal-component.yaml -o compliance/assessment-results.yaml --non-interactive
🔍 Collecting Requirements and Validations for Target: NIST SP 800-53 Rev 5
  • Found 4 Implemented Requirements
  • Found 4 runnable Lula Validations

💡 Findings   
Control ID | Status
si-7       | satisfied
ia-5       | satisfied
ac-3       | satisfied
sc-7       | satisfied

  • OSCAL artifact written to: compliance/assessment-results.yaml
```

| NIST Control | Security Domain | Live Validation Rule | Status |
| :--- | :--- | :--- | :--- |
| **SC-7** | Boundary Protection | `NetworkPolicy` default-deny ingress & egress restricted to DNS (53) | **Satisfied** |
| **AC-3** | Access Enforcement | Cloud-Init `Secret` enforces `ssh_pwauth: false` and `disable_root: true` | **Satisfied** |
| **SI-7** | Information Integrity | CDI `DataVolume` enforces SHA-256 digest verification (PR #4340) | **Satisfied** |
| **IA-5** | Authenticator Management | Linux Cloud-Init enforces key-based auth (`ssh_pwauth: false`) / Windows Sysprep enforces dynamic $\ge 24$-char high-entropy password | **Satisfied** |

---

## 11. Prometheus Observability & Grafana Dashboard

The operator exposes real-time compliance posture, reconciliation latency, checksum integrity outcomes, storage overhead efficiency, and fleet metrics on `:8080/metrics` via `sigs.k8s.io/controller-runtime/pkg/metrics`:

- `uds_vm_compliance_verified{vm="...", namespace="...", control="SI-7|SC-7|AC-3|IA-5"}`: Continuous ATO compliance status gauge (`1` = verified, `0` = non-compliant).
- `uds_vm_compliance_checks_total{control="SI-7|SC-7|AC-3|IA-5", outcome="pass|fail"}`: Cumulative NIST 800-53 compliance evaluation pass/fail counts.
- `uds_vm_checksum_verifications_total{source_type="upload|http|dataSource", outcome="verified|failed|pending"}`: Cryptographic disk image checksum verification outcomes (NIST SI-7).
- `uds_vm_reconcile_duration_seconds{result="success|error"}`: Histogram of `UDSVirtualMachine` compliance reconciliation latency in seconds.
- `uds_vm_reconcile_total{status="success|error"}`: Total successful and errored reconciliation iterations.
- `uds_vm_storage_overhead_ratio{vm="...", namespace="..."}`: Ratio of allocated PVC capacity vs virtual disk size (`~1.06`).
- `uds_vm_phase_status{vm="...", namespace="...", phase="Pending|WaitingForUpload|Provisioning|Ready|IntegrityError|Failed"}`: Lifecycle phase status gauge (`1` for active phase, `0` otherwise).
- `uds_vm_pool_replicas{pool="...", namespace="...", state="desired|active|ready|updated|outdated"}`: Real-time fleet replica counts for `UDSVirtualMachinePool`.

A production-ready declarative dashboard is provided in [`dashboards/uds-vm-overview.json`](dashboards/uds-vm-overview.json).

---

## 12. Build & Verification Commands

```bash
# Compile both the controller and CLI with embedded git commit & version metadata:
make build

# Run full project unit test suite (55 tests across controller, pool reconciler, metrics, CLI, API types) with data-race detection:
make test

# Run live Defense Unicorns Lula OSCAL compliance validation:
make lula-validate

# Query live operator readiness and SLO telemetry (metrics & health endpoints):
make operator-status

# Build operator image and package air-gap Zarf distribution:
make zarf-build
```

> 📖 **Hands-On Verification Runbook:** For a complete, step-by-step testing guide to start from scratch on a Kubernetes/K3s cluster with KubeVirt and CDI, execute negative hash tampering tests, deploy via Zarf, and validate Continuous ATO and Prometheus telemetry, see **[`docs/end-to-end-verification-runbook.md`](docs/end-to-end-verification-runbook.md)**.

---

## 13. Enterprise Fleet Management & Golden Images (Milestone v0.5.0 — Completed)

With single-instance air-gap lifecycle verification, Continuous ATO, and Prometheus telemetry validated in `v0.4.0`, **Milestone v0.5.0** transitions the operator to automated enterprise fleet management.

The complete architectural proposal, CRD schemas, and verification matrix are detailed in **[`docs/plan-golden-images-rolling-updates-persistence.md`](docs/plan-golden-images-rolling-updates-persistence.md)**, and key architectural choices are recorded in **[`docs/adr/`](docs/adr/)**.

### Architectural Pillars of Milestone v0.5.0:

1. **Centralized Image Caching & Copy-on-Write (CoW) Fast Cloning (`Phase 5A` — Implemented in PR #10):**
   - Ingestion and cryptographic verification (NIST SP 800-53 SI-7) executed once into cluster storage via Containerized Data Importer (CDI) `DataSource` objects (`sourceType: dataSource`).
   - `uds-vmctl prep --golden-image --data-source-name <name>` emits both the central CDI `DataVolume`/`DataSource` manifests and consumer `UDSVirtualMachine` manifests.
2. **Dual Storage Topology (`Phase 5A` — Implemented in PR #10):**
   - **Stateless Fleets:** Disposable, immutable virtual machines where the root operating system disk is replaced or destroyed on demand.
   - **Stateful Workloads:** Decoupled secondary `spec.dataDisks[]` bound to independent PVCs (`retentionPolicy: Retain` omits `OwnerReferences` so data survives VM recreation).
3. **Zarf v0.5.0 Air-Gap Golden Image Bundle (`Phase 5B` — Implemented in PR #11):**
   - `zarf.yaml` bundles `crds`, `operator:v0.5.0`, `golden-image-datasource` (`noWait: true`), and `fast-clone-vm` into a single air-gap `.tar.zst` distribution.
4. **Zero-Downtime Rolling Fleet Updates (`Phase 5C` — Implemented in PR #12):**
   - `UDSVirtualMachinePool` (`udsvmpool`) and `PoolReconciler` orchestrate coordinated rolling updates across VM instances (`maxSurge: 1`, `maxUnavailable: 0`) with deterministic template revision hashing and readiness-gated draining.

For full architectural diagrams, implementation phases, and design rationale, review the [Architecture Proposal Document](docs/plan-golden-images-rolling-updates-persistence.md) and [Architecture Decision Records](docs/adr/).



