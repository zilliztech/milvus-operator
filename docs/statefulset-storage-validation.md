# StatefulSet storage lifecycle validation

This is the consolidated verification record for the
[lifecycle guide](statefulset-storage-lifecycle.md) and
[storage-path examples](statefulset-storage-paths.md). It separates the final
December 1, 2026 regression from earlier targeted runs. Earlier bulk-replacement
and opt-in termination results do not establish behavior of the current defaults.
Raw fixtures, credentials and environment snapshots remain private.

## Automated coverage

Controller/API regressions cover:

- Deployment ↔ StatefulSet conversion, diskless workloads, template addition and
  removal, retained PVC reuse, size-only expansion and cleanup after a source
  StatefulSet or Service disappears.
- Dry-run validation before deletion, ownership and descendant UID checks,
  foreground deletion, Pod/PVC references, finalizers, pause and retry/restart
  recovery. Workloads scaled to zero still protect referenced PVCs.
- Retired mount/device history across sidecars, init containers and group
  split/add/rename/merge; explicit replacement volumes and reintroduced templates
  take precedence. Built-in mount order remains stable after detach.
- Sequential QueryNode/DataNode/IndexNode orphan adoption, ascending replacement,
  persistent component/group locks, replica/spec drift, missing/unready Pods and
  reconciler restart at each ordinal. Legacy journals retain recovery coverage.
- The 15-second Ready default, custom intervals, invalid inputs, Ready flapping,
  annotation changes/removal, peer groups and final removed-PVC cleanup.
- The shared 60-second QueryNode termination default for sequential changes,
  both workload-conversion directions and retired-group cleanup; overrides,
  shorter existing limits and unchanged deadlines after restart. Unchanged
  workloads retain their Pod templates and normal termination grace.
- Managed HPA targets, suspension/restoration and external-owner protection;
  IndexNode cleanup behind the Proxy upgrade barrier; foreign Deployment guards;
  user-declared Kafka checksums and Pulsar initialization retry handling.
- Versioned sample admission and rendering, checking that mmap/DiskANN/cache
  settings and actual component mounts agree with `localStorage.path`.

The recorded local checks passed:

```sh
go test -race ./pkg/controllers/... ./apis/... -count=1 -timeout=5m
golangci-lint run --timeout 5m  # v2.15.0
git diff --check
```

For the final tested source, CI run `46640652958` passed all eight jobs, including
unit, normal/upgrade/mixture/NewFeature integration and cluster lifecycle.
The separate Manifest build `46640652858` failed downloading the Pulsar chart
(`618 jwt:expired`); rerun permission was denied. That check is not counted as
passed. Consolidating documentation and commit history did not change runtime
code, tests or samples; it did not constitute another runtime test.

## Final full upgrade and lifecycle regression — December 1

The tested pre-squash source was `3f72c701e416ffaff5a39879a7a3bdced42b480c`.
The source-built image included current manager/tools and chart/template assets;
its digest was `sha256:63b61258190b3290c8ed67d9e899b7bc399e50708266231000bbcafdbfb40c0c`.
The verified runtime manager SHA-256 was
`e6bb919dc4cad30c303541b4f5ec0384fbae76ed72e4181692e4a2ae43e69508`.

The local macOS runner used PyMilvus 2.6.8 against Kubernetes `v1.19.9-20`.
Six existing beta CRs ran Milvus 2.5.25, 2.6.15 and 2.6.17 with pinned images;
the oldest CR dated from June 3, 2026. Their baseline comprised 56 Pods,
40 active workload templates, 21 PVCs and nine ConfigMaps. The original Operator
was a customized installation, not a pristine historical release.

### CRD and old CR compatibility

The shared CRDs already had the current schema. All three passed server-side
dry-run and were applied before the live Operator upgrade; they were not
downgraded for this test. A separate Kubernetes 1.35 API/etcd environment
upgraded saved historical CRDs to the current schema: all six stored beta CR
specs/UIDs survived and accepted the new storage fields. That schema test used
conversion `None` and ran no workload controllers.

A second isolated API test used the production webhook registration functions
and real TLS conversion. An alpha-stored standalone fixture survived migration
to beta storage and alpha/beta reads and edits, preserving its UID, image,
resources, configuration and service settings. This was API conversion coverage,
not a live alpha workload upgrade.

The existing shared installation lacked `--webhook` and serving TLS material.
Alpha reads failed with connection-refused both with the test image and after
restoring the original Operator. All six live instances used beta. Working live
alpha API access therefore remains an installation prerequisite, not a passed
result of this run.

### Upgrade invariance and explicit changes

Each instance received a loaded FLAT collection with 256 deterministic vectors.
Continuous iterations checked seed IDs, vector search, a unique-ID upsert and
strong-consistency readback. Pod/PVC API watches and resource snapshots were
recorded separately from acknowledged writes.

After CRD application, the Operator image and missing HPA RBAC rules were
upgraded. Eighteen complete checks preserved all 56 Pod UIDs/restart counts,
40 active templates/replica counts, 21 PVC UIDs/specs, six CR specs and nine
ConfigMap payloads. The upgrade phases completed **768 successful traffic
iterations and zero failures**. An explicit log-level update also preserved the
Pods under the old CR's `updateConfigMapOnly` setting.

The old migration sample kept its collection loaded throughout. Neither Ready
nor QueryNode termination annotations were set: the 15/60-second defaults were
exercised. Its 100Gi ephemeral-storage request was temporarily reduced to 2Gi
for the two-replica test and restored afterward.

| Explicit operation | Result | Failed traffic iterations |
| --- | --- | ---: |
| Single QueryNode STS → Deployment → diskless STS | Both directions completed | 15 |
| Scale QueryNode to two; DataNode Deployment → two diskless STS Pods | Completed | 0 |
| Attach QueryNode + DataNode disks; restart Operator during QueryNode termination | Four adopted UIDs, four sequential replacements; resumed without resetting the deadline | 0 |
| Expand four PVC requests 20Gi → 21Gi | CSI allocated 30Gi; all Pod UIDs and disk markers preserved | 0 |
| Rename QueryNode group g1 → g2 | Old-group claims removed; new claims used the current 21Gi request | 26 |
| Detach QueryNode + DataNode disks | Four sequential replacements and all four claims removed | 0 |
| DataNode STS → Deployment | Completed | 0 |
| Restore QueryNode through Deployment and original CR | Original single-node topology recovered | 25 |
| Rename group and remove claim templates in one CR edit | Old PVC removed; replacement omitted stale CR mount | 14 |
| Restore original group and 30Gi disk | Original spec and storage recovered | 22 |

Attach/detach replaced ordinals in ascending order with at most one unavailable
migration Pod across the four targets. Minimum observed peer Ready ages were
20s/24s respectively. Removed DataNode claims waited until both replacements had
been Ready for 20s; QueryNode claims waited 16s. No claim deletion began while a
live Pod still consumed it. Selected QueryNode DELETEs used 60 seconds without
changing normal Pod-template grace. No temporary recovery peer, collection
release/reload, zero-grace force deletion or finalizer removal was used.

Two harness corrections are retained in the evidence: expansion initially
required capacity to equal 21Gi instead of being at least the request; only the
Python driver was resumed, leaving workloads and monitors running. Final spec
restoration used JSON Patch instead of Merge Patch to preserve original
`probes: null` and `securityContext: null`; that correction preserved Pod UIDs.
Neither correction manually repaired migration state.

A temporary new 2.5.25 instance covered IndexNode Deployment → diskless STS →
attach → detach → Deployment: **146 successful iterations, zero failures**,
and an independent verification of all **402 vectors**.

### Data and environment restoration

| Existing instance | Successful iterations | Failed iterations | Verified vectors |
| --- | ---: | ---: | ---: |
| Legacy 2.5.25 | 1,090 | 0 | 1,346 |
| Oldest 2.6.17 | 1,542 | 0 | 1,798 |
| Existing storage 2.6.15 | 1,513 | 0 | 1,769 |
| Migration sample 2.6.15 | 1,370 | 102 | 1,626 |
| Other 2.6.15 A | 1,550 | 0 | 1,806 |
| Other 2.6.15 B | 1,542 | 0 | 1,798 |

The 102 failures occurred during explicit target conversions/group changes and
restoration, not during CRD/Operator upgrade or measured sequential attach/detach.
All acknowledged synthetic writes and all **10,143 vectors** passed full
verification, repeated by independent SDK connections. The four preexisting
collections in the oldest instance remained present. Only test collections
were dropped.

The original Operator Pod template, RBAC and all six CR specs were restored;
all instances were Healthy. The 54 unrelated Pod UIDs/restarts, 20 unrelated
PVC UIDs/specs, 38 unrelated active templates/replicas and all nine ConfigMaps
matched baseline. The sample retained its three etcd claims and a recreated
30Gi QueryNode claim. Ordinary cleanup removed the remaining empty test namespace;
no test claims/PVs or monitoring processes remained. Current CRDs were retained.

## Earlier targeted coverage

These runs tested earlier revisions of the same feature; they supplement the
final run and are not presented as reruns on its exact source.

| Coverage | Evidence and scope |
| --- | --- |
| Legacy template compatibility | Synthetic fixtures regenerated byte-for-byte from v1.3.0 release `83a9748`: 42 templates covering Milvus 2.4.23/2.5.27/2.6.15, cluster/standalone, root/non-root and customizations. Service lookup, legacy Secret references, scale/config-only updates, explicit default adoption and foreign-owner guards were exercised. See the [fixture provenance](../pkg/controllers/testdata/operator-v1.3.0/README.md). |
| November 30 live v1.3.0 upgrade | Old controller logic → `1345ad1` preserved 13 Milvus Pod identities and 14 active templates; 463 upgrade/config-only traffic iterations passed. The old binary had a one-line cache-isolation adaptation and reused runtime/chart assets. Independent verification completed data checks after disclosed driver/port-forward teardown failures. |
| Legacy MINIO_PORT boundary | A new `minio` Service caused a newly scaled-out Pod using the retained old template to fail storage initialization; existing Pods stayed healthy. A planned rollout adopted the numeric override and subsequent scale-out passed. The lifecycle guide retains this limitation. |
| Repeated sequential storage, November 27 (`1738974`) | Two 2.6.15 QueryNode/DataNode round trips and three 2.5.25 IndexNode round trips: ten phases, 32 ordered replacements, 16 mount/file checks, and all 219,776 acknowledged new rows verified. The first two drivers had shared-client shutdown errors after stable windows; independent verification passed. The corrected extra 2.5 round exited cleanly. |
| Group cleanup and fault recovery | Live QueryNode split/add/rename/merge, stale mount history, invalid targets, missing StorageClass, held finalizers and Operator restart. Initial drivers had setup/watch gaps; these are recovery evidence, not uninterrupted-availability results. DataNode group identity changes retain unit coverage. |

### Ready interval — November 30 (`87483e7`)

Six phases on grouped QueryNodes (2 + 1) verified 18 ordered replacements, at
most one unavailable Pod, nine file checks and final PVC cleanup gates.

| Scenario | Ready age before next replacement |
| --- | ---: |
| Default attach / detach | 16s / 22s |
| 30s override, Operator restart | 35s |
| 30s override, Ready → NotReady → Ready | 32s after recovery |
| Increase to 90s, then reduce to 30s | 41s |
| Remove 90s override | 23s |

The monitor completed 4,046 query/search pairs without failure and verified
512 rows. The initial unsupported kubectl watch flag and premature port-forward
were corrected before rerunning the complete measured matrix. This custom
interval matrix was QueryNode-only; all three components have unit coverage.

### Actual feature I/O — November 27 (`1738974`)

Already-mounted PVCs backed `/var/lib/milvus/data` on QueryNode and IndexNode
(2.5.25) or DataNode (2.6.15). Each version used two 32,768-row collections with
completed FLAT and DISKANN indexes. Both feature drivers and independent
verification completed successfully.

| Feature | Runtime evidence |
| --- | --- |
| Raw-field mmap | Process mappings matched the PVC device: five mappings under `data/mmap` in 2.5; nine under `data/cache` in 2.6. |
| DISKANN build/query | Builder files and QueryNode index descriptors resolved to PVCs. All 64 self-match searches per version passed, DISKANN counters increased by 64, and process disk reads increased by 21,827,584 / 21,770,240 bytes. Process counters support the file evidence; they are not per-file performance measurements. |
| 2.6 tiered cache | With a 10s TTL, 25s idle reduced local files from 17 to zero and evicted 44,484,756 accounted bytes. Cold rereads restored 17 files and added nine storage GETs; immediate hot rereads added no GETs or cache misses. Results were correct. |

These feature runs did not attach/detach disks while the features were active,
run the exact 2.5.27 sample image, or exercise scalar-index/growing mmap and
memory/disk-pressure eviction. The initial process-name probe was corrected to
identify the Milvus executable after its thread name changed during loading.

## Limits

The results establish behavior only for the tested CRs, versions and storage.
They do not guarantee zero downtime, production throughput, arbitrary historical
CR/admission compatibility, or preservation of arbitrary out-of-band workload
edits. Ready is not collection readiness. Live managed-HPA autoscaling, large
workloads, existing-cluster Milvus binary-version upgrades and dependency data
migrations were not covered by the final full run. Its CSI rounded requested
capacity upward; other provisioners may behave differently.

Earlier single-node restoration needed a temporary peer before the shared
termination default was implemented. The final run supersedes that recovery
result, completing without a peer while explicitly recording query interruptions.
Raw driver failures and original per-run records remain in the local backup;
this summary does not convert partial or corrected runs into uninterrupted ones.
