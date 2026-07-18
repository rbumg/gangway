# Roadmap

Scoped items, roughly in priority order.

- **Kueue-style quota integration.** The capacity check compares sums
  against the live cluster (ADR 0002); real multi-tenant clusters want
  admission against declared quotas per team/queue, with borrowing. Either
  grow a `GangQueue` resource with reserved capacity accounting, or make
  gangway delegate to Kueue when it is installed and keep only the gating
  mechanics.

- **Preemption.** A high-priority gang that fits *if* a lower-priority gang
  is evicted currently just waits. Admission-only preemption (delete a
  victim gang's pods, re-gate them via their controller's recreation) is
  implementable without touching the scheduler, but victim selection and
  PDB interaction need careful design.

- **PodGroup compatibility labels.** Accept the
  `scheduling.x-k8s.io/pod-group` label (coscheduling plugin convention) and
  Volcano's `volcano.sh/task-spec` alongside the native label, so workloads
  written for those stacks can try gangway without template changes.

- **Partial-gang shrink support.** Elastic training (torch elastic, Horovod
  elastic) can start below full size and grow. `minMember` is static today;
  a `minMember`/`maxMember` range with re-admission of the delta would
  cover elastic jobs, but "re-admission" fights the terminal-phase model
  and needs its own state design.

- **Wait-time metrics.** Export per-gang admission wait duration, timeout
  counts by policy, and capacity-block counts from the controller's metrics
  endpoint — the distribution of gate-wait times is the number an ML
  platform team actually tunes against.

- **Webhook fail-closed by default.** Ship `failurePolicy: Fail` with the
  objectSelector once there is enough mileage on the webhook path, instead
  of documenting it as opt-in hardening (README, Limitations).
