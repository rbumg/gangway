# gangway

A minimal gang-scheduling admission layer for Kubernetes: all-or-nothing pod
admission for multi-pod training jobs, built on pod scheduling gates instead
of a custom scheduler.

The failure it prevents: a cluster has 16 GPUs, 8 of them busy. Two 8-GPU
training jobs arrive at once. The kube-scheduler places pods one at a time,
so it hands 4 free GPUs to each job. Both jobs now sit at 4 of 8 workers,
each holding GPUs the other needs, neither able to start, neither willing to
give anything back. Distributed training frameworks rendezvous across all
workers, so partial jobs burn GPU-hours doing nothing — forever, or until a
human notices.

With gangway, neither job's pods reach the scheduler until all 8 of its
workers can go. One job admits and trains on the 8 free GPUs; the other waits
gated, holding nothing.

## How it works

Two cooperating pieces, no custom scheduler and no scheduler plugins:

1. **A mutating webhook gates member pods at CREATE.** Any pod labeled
   `scheduling.rbumg.dev/gang: <name>` gets the scheduling gate
   `scheduling.rbumg.dev/gang` injected. Scheduling gates (Kubernetes 1.27+,
   stable in 1.30) make the kube-scheduler ignore the pod entirely: it is
   Pending with reason `SchedulingGated` and holds no resources.
2. **A controller admits whole gangs.** It reconciles the namespaced `Gang`
   resource (`scheduling.rbumg.dev/v1alpha1`) and watches labeled pods. When
   the number of gated members reaches `spec.minMember` — and, if
   `spec.resourceEstimate` is set, `estimate x minMember` fits into the
   cluster's currently free allocatable capacity — it flips the gang to
   `Ready` and removes the gate from **all** member pods in one reconcile
   pass. Below quorum it removes none. There is no partial admission by
   design; the status flip comes first so a crash mid-release resumes, not
   re-decides.
3. **After admission the gang stays open.** Pods created later for a Ready
   gang (a restarted worker, a scaled-up replica) are gated by the webhook
   like everything else and released immediately by the controller — the
   quorum was already paid.
4. **Gangs that never fill time out.** A gang Pending past
   `spec.timeoutSeconds` is closed out according to `spec.timeoutPolicy`:
   `Keep` parks the pods gated (default), `Delete` removes them (their
   workload controller recreates them gated, effectively parking the
   workload), `Release` abandons gang semantics and hands members to the
   scheduler individually. `Keep`/`Delete` end in phase `TimedOut`, `Release`
   in `Released`; all three are terminal — recreate the Gang to retry.
5. **Deleting a Gang never strands pods.** A finalizer strips remaining
   gates before the object goes away.

`status.phase` moves from `Pending` to exactly one of `Ready`, `TimedOut`,
or `Released`.

```
                       webhook                              controller
pod (gang label) ──▶ inject gate ──▶ Pending (SchedulingGated) ─┐
pod (gang label) ──▶ inject gate ──▶ Pending (SchedulingGated) ─┼─ gated >= minMember?
pod (no label)   ──▶ untouched   ──▶ scheduled normally         │  capacity looks free?
                                                                ▼
                                          remove ALL gates in one pass ──▶ kube-scheduler
```

## Install

Requires Kubernetes 1.27+ (scheduling gates enabled; on by default since
1.27) and `kubectl` configured against the cluster.

```sh
kubectl apply -f config/crd
kubectl apply -f config/manager/manager.yaml   # creates gangway-system
kubectl apply -f config/rbac
kubectl apply -f config/webhook/service.yaml
kubectl apply -f config/webhook/manifests.yaml
```

`make deploy` applies all of the above in one step. The published image is
referenced as `ghcr.io/rbumg/gangway:latest`; build your own with
`make docker-build docker-push IMG=<registry>/gangway:<tag>`.

### Webhook certificates

The webhook server needs a TLS certificate the API server trusts. Two
documented paths, pick one:

- **cert-manager** (recommended): `kubectl apply -f
  config/webhook/certificate.yaml` creates a self-signed Issuer and a
  Certificate for `gangway-webhook.gangway-system.svc`; the
  `cert-manager.io/inject-ca-from` annotation on the webhook configuration
  does the rest.
- **Self-signed script** (no dependencies, demo-grade):
  `./hack/webhook-certs.sh` generates a throwaway CA, writes the
  `gangway-webhook-cert` Secret the Deployment mounts, and patches the
  `caBundle` into the webhook configuration.

## Usage

Declare the gang, then create the workload whose pod template carries the
label:

```yaml
apiVersion: scheduling.rbumg.dev/v1alpha1
kind: Gang
metadata:
  name: train-llm
  namespace: default
spec:
  minMember: 8
  timeoutSeconds: 600
  timeoutPolicy: Delete
  resourceEstimate:        # per member; optional
    cpu: "4"
    memory: 16Gi
    nvidia.com/gpu: "1"
---
apiVersion: batch/v1
kind: Job
metadata:
  name: train-llm
spec:
  completions: 8
  parallelism: 8
  completionMode: Indexed
  template:
    metadata:
      labels:
        scheduling.rbumg.dev/gang: train-llm   # membership is just this label
    spec:
      restartPolicy: Never
      containers:
      - name: worker
        image: ghcr.io/acme/trainer:2.3
        resources:
          requests:
            nvidia.com/gpu: "1"
          limits:
            nvidia.com/gpu: "1"
```

Both are in `config/samples/scheduling_v1alpha1_gang.yaml`. Ordering does
not matter: pods created before their Gang are gated and wait; a Gang
created before its pods sits at 0 members.

```sh
$ kubectl get gangs
NAME        MINMEMBER   GATED   PHASE     AGE
train-llm   8           5       Pending   12s

$ kubectl get pods -l scheduling.rbumg.dev/gang=train-llm
NAME              READY   STATUS            RESTARTS   AGE
train-llm-0-x7c   0/1     SchedulingGated   0          12s
...

# eighth pod appears, capacity fits:
$ kubectl get gangs
NAME        MINMEMBER   GATED   PHASE   AGE
train-llm   8           0       Ready   41s
```

When admission is blocked, the `Admitted` condition says why:

```sh
$ kubectl get gang train-llm -o jsonpath='{.status.conditions[?(@.type=="Admitted")].message}'
insufficient nvidia.com/gpu: gang needs 1 x 8, cluster has 5 free
```

### Spec fields

| Field              | Type         | Required | Description                                                                    |
| ------------------ | ------------ | -------- | ------------------------------------------------------------------------------ |
| `minMember`        | int          | yes      | Gated members required before anyone is released. All-or-nothing.              |
| `timeoutSeconds`   | int          | no       | Deadline (from Gang creation) to reach quorum. 0/unset waits forever.          |
| `timeoutPolicy`    | enum         | no       | `Keep` (default), `Delete`, or `Release` — what happens to pods on timeout.    |
| `resourceEstimate` | ResourceList | no       | Per-member request (e.g. `cpu`, `memory`, `nvidia.com/gpu`) for the advisory capacity pre-check. Unset disables the check. |

### Status fields

| Field        | Description                                                        |
| ------------ | ------------------------------------------------------------------ |
| `phase`      | `Pending`, `Ready`, `Released`, or `TimedOut`.                     |
| `gatedPods`  | Member pods currently holding the gate.                            |
| `admittedAt` | When quorum was reached and gate removal began.                    |
| `conditions` | `Admitted` condition with reason and message (why not, if not).    |

## Demo on kind

```sh
kind create cluster
make docker-build IMG=gangway:dev
kind load docker-image gangway:dev
# point config/manager/manager.yaml at gangway:dev, then:
make deploy
./hack/webhook-certs.sh          # or install cert-manager + certificate.yaml
kubectl apply -f config/samples/scheduling_v1alpha1_gang.yaml
kubectl get pods -w              # 8 pods SchedulingGated, then all released together
```

A kind cluster has no GPUs; drop `resourceEstimate` (and the GPU requests)
from the sample or the capacity check will rightly refuse to admit.

## What this is not

Honest comparison, because the name "Kueue-lite" invites it:

- **[Kueue](https://kueue.sigs.k8s.io)** does quota management, workload
  queueing with fairness across tenants, preemption, and admission — gangway
  does admission only. No quotas, no queues, no priorities, no fairness:
  gangs admit in whatever order they happen to reach quorum and fit.
- **[Volcano](https://volcano.sh)** is a full second scheduler with
  PodGroups, fair-share, and bin-packing awareness. gangway deliberately
  never replaces or races the kube-scheduler; it only decides *when* the
  default scheduler gets to see the pods.
- If you need any of the above, use them. gangway is for clusters where
  installing a scheduling stack is not on the table but two training jobs
  deadlocking on GPUs is.

## Limitations

Design choices, stated plainly:

- **The capacity check is advisory.** It compares resource sums, not
  placements: no bin-packing, no affinity/taint awareness beyond skipping
  cordoned and NoSchedule-tainted nodes, and it races with every other
  scheduler and autoscaler between check and bind. A gang can pass the check
  and still not fit (fragmentation), or be released and lose its capacity to
  a faster pod. It removes the obvious deadlocks, not all of them. Errors
  running the check admit permissively by default; `--strict-capacity`
  inverts that.
- **The webhook fails open.** `failurePolicy: Ignore` means labeled pods
  created while the webhook is down are never gated and schedule normally.
  The webhook configuration's `objectSelector` restricts it to gang-labeled
  pods, so switching to `Fail` is safe hardening — see the comment in
  `config/webhook/manifests.yaml`.
- **Quorum counts pods, not readiness.** A member that is gated counts; what
  happens after release (image pulls failing, crash loops) is the workload's
  problem. gangway admits gangs, it does not babysit them.
- **Terminal phases are terminal.** `TimedOut` and `Released` gangs never
  admit; recreate the Gang to retry. With `timeoutPolicy: Delete` the
  recreated pods are gated again and parked, which is the point.
- **One namespace per gang.** Members are the labeled pods in the Gang's
  namespace, nothing else.

## Configuration

The manager binary accepts the following flags:

| Flag                          | Default | Description                                                        |
| ----------------------------- | ------- | ------------------------------------------------------------------ |
| `--strict-capacity`           | `false` | Block admission when the capacity check cannot run.                |
| `--enable-webhook`            | `true`  | Serve the pod-mutating webhook (disable for cert-less local runs). |
| `--webhook-port`              | `9443`  | Webhook server port.                                               |
| `--webhook-cert-dir`          | —       | Directory with `tls.crt`/`tls.key` for the webhook server.         |
| `--leader-elect`              | `false` | Enable leader election.                                            |
| `--metrics-bind-address`      | `:8080` | Metrics endpoint address.                                          |
| `--metrics-secure`            | `false` | Serve metrics over HTTPS with authn/authz.                         |
| `--health-probe-bind-address` | `:8081` | Health/readiness probe address.                                    |

Health is served at `/healthz`; readiness at `/readyz` additionally waits
for the webhook server when it is enabled.

## Development

Requires Go 1.26+. Tooling versions are pinned in the `Makefile`.

```sh
make build      # build the manager binary into bin/
make test       # go test -race ./...
make vet        # go vet ./...
make lint       # golangci-lint
make manifests  # regenerate config/crd, config/rbac, config/webhook
make generate   # regenerate DeepCopy methods
make run        # run the controller against ~/.kube/config, webhook off
```

Tests use controller-runtime's fake client and invoke the webhook handler
directly with constructed AdmissionRequests; nothing needs envtest or a
cluster. Covered paths: gate injection only for labeled pods, idempotency,
pre-bound pods, no admission below quorum, all-or-nothing release at quorum,
capacity rejection against fake nodes, permissive-vs-strict check failures,
all three timeout policies, quorum-beats-timeout, stragglers after Ready,
and finalizer cleanup.

### Layout

```
api/v1alpha1/        Gang CRD types, group registration, generated DeepCopy
internal/webhook/    pod-mutating webhook (gate injection)
internal/controller/ gang reconciler: quorum, timeout, stragglers, finalizer
internal/capacity/   advisory capacity pre-check
cmd/                 manager entrypoint
config/crd/          generated CustomResourceDefinition
config/rbac/         ServiceAccount, ClusterRole/Binding, leader election
config/webhook/      webhook configuration, Service, cert-manager Certificate
config/manager/      controller Deployment
config/samples/      Gang + Job sample
hack/                self-signed webhook cert script
```

## License

MIT. See [LICENSE](LICENSE).
