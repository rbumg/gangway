# ADR 0002: Advisory capacity check, permissive by default

## Status

Accepted

## Context

Quorum alone does not prevent the deadlock this project exists for. Two
8-member gangs can both fill up while the cluster only has room for one;
admitting both just moves the half-scheduled stalemate past the gate. A real
solution is reservation-based admission (Kueue's quota model), which
requires owning cluster capacity accounting end to end.

The controller can, however, cheaply approximate "does this gang obviously
not fit": sum allocatable resources across schedulable nodes, subtract the
requests of scheduled non-terminal pods, and compare against
`resourceEstimate x minMember` (`internal/capacity/capacity.go`).

That approximation is wrong in well-understood ways: it ignores bin-packing
and fragmentation (8 free GPUs spread 1-per-node cannot host an 8-GPU
single-node member), affinity, topology spread, and taint tolerations; and
it races with every other actor between check and bind.

## Decision

Run the check as a pre-admission filter, but treat it as advisory:

- It only runs when the Gang declares a `resourceEstimate`; no estimate, no
  opinion.
- A definitive "does not fit" blocks admission, sets the
  `InsufficientCapacity` condition, and re-checks on a 15s requeue (nothing
  watches node capacity).
- A check that *cannot run* (API errors) admits permissively by default and
  logs. The `--strict-capacity` flag inverts this, treating an unanswerable
  check as a veto.

## Consequences

- The obvious deadlocks — releasing a gang into a cluster that visibly lacks
  its aggregate footprint — are prevented, which is most of the practical
  value.
- False admits remain possible (fragmentation, races); the gang then sits
  partially scheduled exactly as if there were no check. gangway does not
  claim otherwise: the check narrows the window, it does not close it.
- False blocks are also possible (a resource freed between requeues); these
  cost only latency, bounded by the requeue interval.
- Permissive-by-default means a broken kubelet API or RBAC mistake degrades
  to "no capacity checking" rather than "no admission at all" — the failure
  mode that loses the least for a tool whose core guarantee is quorum, not
  quota. Operators who prefer the opposite trade run `--strict-capacity`.
- The estimate is trusted, not verified against the pods' actual requests.
  Lying to the check only sabotages your own gang.
