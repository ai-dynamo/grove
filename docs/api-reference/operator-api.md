# API Reference

## Packages
- [grove.io/v1alpha1](#groveiov1alpha1)
- [grove.io/v1beta1](#groveiov1beta1)
- [operator.config.grove.io/v1alpha1](#operatorconfiggroveiov1alpha1)
- [operator.config.grove.io/v1beta1](#operatorconfiggroveiov1beta1)


## grove.io/v1alpha1


### Resource Types
- [ClusterTopologyBinding](#clustertopologybinding)
- [PodClique](#podclique)
- [PodCliqueScalingGroup](#podcliquescalinggroup)
- [PodCliqueSet](#podcliqueset)
- [PodGangMap](#podgangmap)



#### AutoScalingConfig



AutoScalingConfig defines the configuration for the horizontal pod autoscaler.



_Appears in:_
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)
- [PodCliqueSpec](#podcliquespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `minReplicas` _integer_ | MinReplicas is the lower limit for the number of replicas for the target resource.<br />It will be used by the horizontal pod autoscaler to determine the minimum number of replicas to scale-in to.<br />If not specified, it defaults to the MinAvailable of the PodClique or PodCliqueScalingGroup, or to 0 if MinAvailable is not set. |  |  |
| `maxReplicas` _integer_ | maxReplicas is the upper limit for the number of replicas to which the autoscaler can scale up.<br />It cannot be less that minReplicas. |  |  |
| `metrics` _[MetricSpec](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#metricspec-v2-autoscaling) array_ | Metrics contains the specifications for which to use to calculate the<br />desired replica count (the maximum replica count across all metrics will<br />be used).  The desired replica count is calculated multiplying the<br />ratio between the target value and the current value by the current<br />number of pods.  Ergo, metrics used must decrease as the pod count is<br />increased, and vice versa.  See the individual metric source types for<br />more information about how each type of metric must respond.<br />If not set, the default metric will be set to 80% average CPU utilization. |  |  |


#### CliqueStartupType

_Underlying type:_ _string_

CliqueStartupType defines the order in which each PodClique is started.

_Validation:_
- Enum: [CliqueStartupTypeAnyOrder CliqueStartupTypeInOrder CliqueStartupTypeExplicit]

_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description |
| --- | --- |
| `CliqueStartupTypeAnyOrder` | CliqueStartupTypeAnyOrder defines that the cliques can be started in any order. This allows for concurrent starts of cliques.<br />This is the default CliqueStartupType.<br /> |
| `CliqueStartupTypeInOrder` | CliqueStartupTypeInOrder defines that the cliques should be started in the order they are defined in the PodGang Cliques slice.<br /> |
| `CliqueStartupTypeExplicit` | CliqueStartupTypeExplicit defines that the cliques should be started after the cliques defined in PodClique.StartsAfter have started.<br /> |


#### ClusterTopologyBinding



ClusterTopologyBinding defines Grove's source-of-truth topology hierarchy and how it
binds to topology resources used by topology-aware scheduler backends.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1alpha1` | | |
| `kind` _string_ | `ClusterTopologyBinding` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[ClusterTopologyBindingSpec](#clustertopologybindingspec)_ | Spec defines the source-of-truth topology hierarchy and backend binding configuration. |  |  |
| `status` _[ClusterTopologyBindingStatus](#clustertopologybindingstatus)_ | Status reports the observed state of backend topology bindings derived from this resource. |  |  |


#### ClusterTopologyBindingSpec



ClusterTopologyBindingSpec defines the desired topology hierarchy and backend binding behavior.



_Appears in:_
- [ClusterTopologyBinding](#clustertopologybinding)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `levels` _[TopologyLevel](#topologylevel) array_ | Levels is the source-of-truth ordered topology hierarchy, from broadest to<br />narrowest scope, that Grove exposes to workloads and uses when reconciling<br />backend-specific topology resources.<br />Uniqueness of domain and key is enforced by the ClusterTopologyBinding validating webhook. |  | MinItems: 1 <br /> |
| `schedulerTopologyBindings` _[SchedulerTopologyBinding](#schedulertopologybinding) array_ | SchedulerTopologyBindings declares how this ClusterTopologyBinding maps to<br />each scheduler backend's topology resource.<br />For each enabled TopologyAwareBackend, the operator checks whether an<br />entry for that backend exists in this list:<br />- If absent: the operator creates and manages the backend topology resource from Levels.<br />- If present: the named backend topology resource is treated as externally<br />  managed, and the operator only checks it for drift against Levels. |  |  |


#### ClusterTopologyBindingStatus



ClusterTopologyBindingStatus defines the observed state of backend topology bindings
for this ClusterTopologyBinding.



_Appears in:_
- [ClusterTopologyBinding](#clustertopologybinding)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `observedGeneration` _integer_ | ObservedGeneration is the most recent generation observed by the controller. |  |  |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#condition-v1-meta) array_ | Conditions represents the latest available observations of the ClusterTopologyBinding. |  |  |
| `schedulerTopologyStatuses` _[SchedulerTopologyStatus](#schedulertopologystatus) array_ | SchedulerTopologyStatuses reports whether each scheduler backend's topology<br />resource is in sync with this ClusterTopologyBinding. |  |  |


#### ErrorCode

_Underlying type:_ _string_

ErrorCode is a custom error code that uniquely identifies an error.



_Appears in:_
- [LastError](#lasterror)



#### HeadlessServiceConfig



HeadlessServiceConfig defines the config options for the headless service.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `publishNotReadyAddresses` _boolean_ | PublishNotReadyAddresses if set to true will publish the DNS records of pods even if the pods are not ready.<br /> if not set, it defaults to true. | true |  |


#### LastError



LastError captures the last error observed by the controller when reconciling an object.



_Appears in:_
- [PodCliqueScalingGroupStatus](#podcliquescalinggroupstatus)
- [PodCliqueSetStatus](#podcliquesetstatus)
- [PodCliqueStatus](#podcliquestatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `code` _[ErrorCode](#errorcode)_ | Code is the error code that uniquely identifies the error. |  |  |
| `description` _string_ | Description is a human-readable description of the error. |  |  |
| `observedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | ObservedAt is the time at which the error was observed. |  |  |




#### LastOperationState

_Underlying type:_ _string_

LastOperationState is a string alias for the state of the last operation.



_Appears in:_
- [LastOperation](#lastoperation)

| Field | Description |
| --- | --- |
| `Processing` | LastOperationStateProcessing indicates that the last operation is in progress.<br /> |
| `Succeeded` | LastOperationStateSucceeded indicates that the last operation succeeded.<br /> |
| `Error` | LastOperationStateError indicates that the last operation completed with errors and will be retried.<br /> |


#### LastOperationType

_Underlying type:_ _string_

LastOperationType is a string alias for the type of the last operation.



_Appears in:_
- [LastOperation](#lastoperation)

| Field | Description |
| --- | --- |
| `Reconcile` | LastOperationTypeReconcile indicates that the last operation was a reconcile operation.<br /> |
| `Delete` | LastOperationTypeDelete indicates that the last operation was a delete operation.<br /> |


#### PCSGResourceSharingFilter



PCSGResourceSharingFilter controls which child PodCliques of a PCSG receive the ResourceClaims.



_Appears in:_
- [PCSGResourceSharingSpec](#pcsgresourcesharingspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `childCliqueNames` _string array_ | ChildCliqueNames limits distribution to the named child PodCliques within this scaling group. |  |  |


#### PCSGResourceSharingSpec



PCSGResourceSharingSpec defines resource sharing at the PCSG level. The filter
can only target child PodCliques within the scaling group.



_Appears in:_
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the referenced template. Resolved by first looking up<br />PodCliqueSetTemplateSpec.ResourceClaimTemplates; if no match is found,<br />the operator looks for a Kubernetes ResourceClaimTemplate object in the<br />target namespace. Internal templates shadow external ones with the same name. |  |  |
| `namespace` _string_ | Namespace of the external ResourceClaimTemplate. When set, the name is<br />resolved as an external Kubernetes ResourceClaimTemplate in the given<br />namespace. When empty, defaults to the PCS namespace during resolution. |  |  |
| `scope` _[ResourceSharingScope](#resourcesharingscope)_ | Scope determines the sharing granularity for the ResourceClaims created from<br />this template. |  | Enum: [AllReplicas PerReplica] <br /> |
| `filter` _[PCSGResourceSharingFilter](#pcsgresourcesharingfilter)_ | Filter narrows the scope by restricting which child PodCliques receive<br />the ResourceClaims. If absent, all PodCliques in the group receive them. |  |  |


#### PCSResourceSharingFilter



PCSResourceSharingFilter controls which children of a PCS receive the ResourceClaims.



_Appears in:_
- [PCSResourceSharingSpec](#pcsresourcesharingspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `childCliqueNames` _string array_ | ChildCliqueNames limits distribution to the named immediate child PodCliques. |  |  |
| `childScalingGroupNames` _string array_ | ChildScalingGroupNames limits distribution to the named immediate child PodCliqueScalingGroups. |  |  |


#### PCSResourceSharingSpec



PCSResourceSharingSpec defines resource sharing at the PCS level. The filter
can target both child PodCliques and child PodCliqueScalingGroups.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the referenced template. Resolved by first looking up<br />PodCliqueSetTemplateSpec.ResourceClaimTemplates; if no match is found,<br />the operator looks for a Kubernetes ResourceClaimTemplate object in the<br />target namespace. Internal templates shadow external ones with the same name. |  |  |
| `namespace` _string_ | Namespace of the external ResourceClaimTemplate. When set, the name is<br />resolved as an external Kubernetes ResourceClaimTemplate in the given<br />namespace. When empty, defaults to the PCS namespace during resolution. |  |  |
| `scope` _[ResourceSharingScope](#resourcesharingscope)_ | Scope determines the sharing granularity for the ResourceClaims created from<br />this template. |  | Enum: [AllReplicas PerReplica] <br /> |
| `filter` _[PCSResourceSharingFilter](#pcsresourcesharingfilter)_ | Filter narrows the scope by restricting which children receive the<br />ResourceClaims. If absent, all children receive them (broadcast). |  |  |


#### PodClique



PodClique is a set of pods running the same image.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1alpha1` | | |
| `kind` _string_ | `PodClique` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[PodCliqueSpec](#podcliquespec)_ | Spec defines the specification of a PodClique. |  |  |
| `status` _[PodCliqueStatus](#podcliquestatus)_ | Status defines the status of a PodClique. |  |  |


#### PodCliqueScalingGroup



PodCliqueScalingGroup is the schema to define scaling groups that is used to scale a group of PodClique's.
An instance of this custom resource will be created for every pod clique scaling group defined as part of PodCliqueSet.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1alpha1` | | |
| `kind` _string_ | `PodCliqueScalingGroup` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[PodCliqueScalingGroupSpec](#podcliquescalinggroupspec)_ | Spec is the specification of the PodCliqueScalingGroup. |  |  |
| `status` _[PodCliqueScalingGroupStatus](#podcliquescalinggroupstatus)_ | Status is the status of the PodCliqueScalingGroup. |  |  |


#### PodCliqueScalingGroupConfig



PodCliqueScalingGroupConfig is a group of PodClique's that are scaled together.
Each member PodClique.Replicas will be computed as a product of PodCliqueScalingGroupConfig.Replicas and PodCliqueTemplateSpec.Spec.Replicas.
NOTE: If a PodCliqueScalingGroupConfig is defined, then for the member PodClique's, individual AutoScalingConfig cannot be defined.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `snapshot` _[SnapshotPolicy](#snapshotpolicy)_ | Snapshot enables capture and restore for this group's replicas. A member clique<br />participates when it has snapshot settings. |  |  |
| `name` _string_ | Name is the name of the PodCliqueScalingGroupConfig. This should be unique within the PodCliqueSet.<br />It allows consumers to give a semantic name to a group of PodCliques that needs to be scaled together. |  |  |
| `cliqueNames` _string array_ | CliqueNames is the ordered list of PodClique names that are part of the scaling group.<br />The order determines the group-wide pod indices exposed through the<br />grove.io/podcliquescalinggroup-pod-index Pod label and GROVE_PCSG_POD_INDEX environment variable. |  |  |
| `annotations` _object (keys:string, values:string)_ | Annotations is an unstructured key value map stored with a resource that may be<br />set by external tools to store and retrieve arbitrary metadata. They are not<br />queryable and should be preserved when modifying objects.<br />More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/annotations |  |  |
| `replicas` _integer_ | Replicas is the desired number of replicas for the scaling group at template level.<br />This allows one to control the replicas of the scaling group at startup.<br />If not specified, it defaults to 1. | 1 |  |
| `minAvailable` _integer_ | MinAvailable serves two purposes:<br />Gang Scheduling:<br />It defines the minimum number of replicas that are guaranteed to be gang scheduled.<br />Gang Termination:<br />It defines the minimum requirement of available replicas for a PodCliqueScalingGroup.<br />Violation of this threshold for a duration beyond TerminationDelay will result in termination of the PodCliqueSet replica that it belongs to.<br />Default: If not specified, it defaults to 1.<br />Constraints:<br />MinAvailable cannot be greater than Replicas.<br />If ScaleConfig is defined then its MinAvailable should not be less than ScaleConfig.MinReplicas. | 1 |  |
| `scaleConfig` _[AutoScalingConfig](#autoscalingconfig)_ | ScaleConfig is the horizontal pod autoscaler configuration for the pod clique scaling group. |  |  |
| `rollingUpdate` _[RollingUpdateConfiguration](#rollingupdateconfiguration)_ | RollingUpdate is the per-component update configuration for this PodCliqueScalingGroup.<br />It governs the rolling update of every constituent member PodClique. The member<br />PodCliqueTemplateSpecs must not carry their own RollingUpdate. |  |  |
| `resourceSharing` _[PCSGResourceSharingSpec](#pcsgresourcesharingspec) array_ | ResourceSharing defines shared ResourceClaims at the PCSG level.<br />Each entry references a template (internal or external) and specifies a Scope:<br />  - AllReplicas: one RC for the entire PCSG, shared across all replicas<br />  - PerReplica: one RC per PCSG replica, shared across all PCLQs in that replica<br />The optional Filter field controls which PodCliques receive the claims.<br />At PCSG level, only childCliqueNames filtering is available. |  |  |
| `topologyConstraint` _[TopologyConstraint](#topologyconstraint)_ | TopologyConstraint defines topology placement requirements for PodCliqueScalingGroup.<br />Must be equal to or stricter than parent PodCliqueSet constraints. |  |  |


#### PodCliqueScalingGroupSpec



PodCliqueScalingGroupSpec is the specification of the PodCliqueScalingGroup.



_Appears in:_
- [PodCliqueScalingGroup](#podcliquescalinggroup)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicas` _integer_ | Replicas is the desired number of replicas for the PodCliqueScalingGroup.<br />If not specified, it defaults to 1. | 1 |  |
| `minAvailable` _integer_ | MinAvailable specifies the minimum number of ready replicas required for a PodCliqueScalingGroup to be considered operational.<br />A PodCliqueScalingGroup replica is considered "ready" when its associated PodCliques have sufficient ready or starting pods.<br />If MinAvailable is breached, it will be used to signal that the PodCliqueScalingGroup is no longer operating with the desired availability.<br />MinAvailable cannot be greater than Replicas. If ScaleConfig is defined then its MinAvailable should not be less than ScaleConfig.MinReplicas.<br />It serves two main purposes:<br />1. Gang Scheduling: MinAvailable defines the minimum number of replicas that are guaranteed to be gang scheduled.<br />2. Gang Termination: MinAvailable is used as a lower bound below which a PodGang becomes a candidate for Gang termination.<br />If not specified, it defaults to 1. | 1 |  |
| `cliqueNames` _string array_ | CliqueNames is the list of PodClique names that are configured in the<br />matching PodCliqueScalingGroup in PodCliqueSet.Spec.Template.PodCliqueScalingGroupConfigs. |  |  |


#### PodCliqueScalingGroupStatus



PodCliqueScalingGroupStatus is the status of the PodCliqueScalingGroup.



_Appears in:_
- [PodCliqueScalingGroup](#podcliquescalinggroup)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicas` _integer_ | Replicas is the observed number of replicas for the PodCliqueScalingGroup. |  |  |
| `scheduledReplicas` _integer_ | ScheduledReplicas is the number of replicas that are scheduled for the PodCliqueScalingGroup.<br />A replica of PodCliqueScalingGroup is considered "scheduled" when at least MinAvailable number<br />of pods in each constituent PodClique has been scheduled. | 0 |  |
| `availableReplicas` _integer_ | AvailableReplicas is the number of PodCliqueScalingGroup replicas that are available.<br />A PodCliqueScalingGroup replica is considered available when all constituent PodClique's have<br />PodClique.Status.ReadyReplicas greater than or equal to PodClique.Spec.MinAvailable | 0 |  |
| `updatedReplicas` _integer_ | UpdatedReplicas is the number of PodCliqueScalingGroup replicas that correspond with the latest PodCliqueSetGenerationHash. | 0 |  |
| `selector` _string_ | Selector is the selector used to identify the pods that belong to this scaling group. |  |  |
| `observedGeneration` _integer_ | ObservedGeneration is the most recent generation observed by the controller. |  |  |
| `lastErrors` _[LastError](#lasterror) array_ | LastErrors captures the last errors observed by the controller when reconciling the PodClique. |  |  |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#condition-v1-meta) array_ | Conditions represents the latest available observations of the PodCliqueScalingGroup by its controller. |  |  |
| `currentPodCliqueSetGenerationHash` _string_ | CurrentPodCliqueSetGenerationHash establishes a correlation to PodCliqueSet generation hash indicating<br />that the spec of the PodCliqueSet at this generation is fully realized in the PodCliqueScalingGroup. |  |  |
| `updateProgress` _[PodCliqueScalingGroupUpdateProgress](#podcliquescalinggroupupdateprogress)_ | UpdateProgress provides details about the ongoing update of the PodCliqueScalingGroup. |  |  |


#### PodCliqueScalingGroupUpdateProgress



PodCliqueScalingGroupUpdateProgress provides details about the ongoing update of the PodCliqueScalingGroup.



_Appears in:_
- [PodCliqueScalingGroupStatus](#podcliquescalinggroupstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `updateStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateStartedAt is the time at which the update started. |  |  |
| `updateEndedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateEndedAt is the time at which Grove does not have any work pending to manifest the update according to the<br />configured update strategy. For rolling update strategies where Grove handles the orchestration, while the update is<br />still in progress it will be nil, and will be set once the update finishes where all PodCliques are replaced by<br />Grove with the latest specification. For the OnDelete strategy, it is set to the same time as UpdateStartedAt, which<br />implies that there is no work pending on Grove. |  |  |
| `lastProgressedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | LastProgressedAt is the time at which the rolling update last made progress, meaning the number of<br />updated replicas increased. The ProgressDeadline is measured from it, and it is nil while no update is in<br />progress. |  |  |
| `podCliqueSetGenerationHash` _string_ | PodCliqueSetGenerationHash is the generation hash corresponding to the latest PodCliqueSet spec that this<br />PodCliqueScalingGroup should converge to. PodCliqueScalingGroupStatus.CurrentPodCliqueSetGenerationHash is set to<br />this hash once UpdateEndedAt is set, which marks the end of the update. |  |  |
| `updatedPodCliquesCount` _integer_ | UpdatedPodCliquesCount is the number of PodCliques that have been updated to the desired<br />PodCliqueSet generation hash. Recomputed each reconcile from child generation-hash labels. | 0 |  |
| `totalPodCliquesCount` _integer_ | TotalPodCliquesCount is the total number of PodCliques expected to exist for the PodCliqueScalingGroup<br />at the current spec. | 0 |  |


#### PodCliqueSet



PodCliqueSet is a set of PodGangs defining specification on how to spread and manage a gang of pods and monitoring their status.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1alpha1` | | |
| `kind` _string_ | `PodCliqueSet` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[PodCliqueSetSpec](#podcliquesetspec)_ | Spec defines the specification of the PodCliqueSet. |  |  |
| `status` _[PodCliqueSetStatus](#podcliquesetstatus)_ | Status defines the status of the PodCliqueSet. |  |  |


#### PodCliqueSetReplicaReplacementProgress



PodCliqueSetReplicaReplacementProgress captures structural replacement progress for the source replica identified by
PodCliqueSetReplicaUpdateProgress.ReplicaIndex.



_Appears in:_
- [PodCliqueSetReplicaUpdateProgress](#podcliquesetreplicaupdateprogress)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `targetReplicaIndex` _integer_ | TargetReplicaIndex is the PodCliqueSet replica index created from the latest PodCliqueSet template. |  |  |
| `sourceCleanupCompletedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | SourceCleanupCompletedAt is the time when every applicable replica-scoped component confirmed<br />cleanup of the source replica identified by PodCliqueSetReplicaUpdateProgress.ReplicaIndex.<br />Grove persists this confirmation across reconciliations and operator restarts.<br />A same-index replacement requires this confirmation before creating target resources, so source<br />cleanup cannot delete newly created resources at the shared index. A different-index replacement<br />allows target creation while source cleanup is pending. Both replacement forms require confirmed<br />source cleanup before completion can be recorded.<br />This confirmation belongs to the source cleanup of this replacement attempt. Reusing the source<br />index as another replacement's target does not invalidate it. |  |  |
| `retiredSourceReplicaIndices` _integer array_ | RetiredSourceReplicaIndices lists source PodCliqueSet replica indices from earlier replacement<br />attempts whose resources still require cleanup. These indices remain reserved until cleanup completes.<br />The replacement cannot complete, or have its canceled progress removed, while this list is non-empty.<br />A nil or empty list means no retired-source cleanup remains pending. |  |  |
| `canceledAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | CanceledAt is the time when the replacement stopped contributing its target to the projected PodCliqueSet identity<br />set. |  |  |
| `cancellationMessage` _string_ | CancellationMessage explains why the replacement was canceled. |  |  |


#### PodCliqueSetReplicaUpdateProgress



PodCliqueSetReplicaUpdateProgress captures the progress of an update for a specific PodCliqueSet replica.



_Appears in:_
- [PodCliqueSetUpdateProgress](#podcliquesetupdateprogress)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicaIndex` _integer_ | ReplicaIndex is the replica being updated. During replica recreation, it is the source replica being replaced. |  |  |
| `replacement` _[PodCliqueSetReplicaReplacementProgress](#podcliquesetreplicareplacementprogress)_ | Replacement captures structural replacement progress for the source replica identified by ReplicaIndex.<br />It is populated only during PodCliqueSet replica recreation. |  |  |
| `updateStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateStartedAt is the time at which the update started for this PodCliqueSet replica index. |  |  |
| `updateEndedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateEndedAt is the time at which the update ended for this PodCliqueSet replica index.<br />The update ends when all child resources have been updated with the latest specification, when all Pods are<br />running the latest specification. |  |  |
| `inFlightEpochs` _string array_ | InFlightEpochs are the grove.io/epochs of the PodGangs currently being rolled<br />(in flight) for this replica's coherent update. The orchestrator waits for the<br />PodGangs at these epochs to become ready before advancing to the next iteration.<br />Today a single epoch is in flight at a time; the field is a list so that a future<br />iteration supporting concurrent in-flight batches needs no API change. It is cleared<br />once the coherent update for this replica completes. |  |  |
| `message` _string_ | Message describes the current reason the orchestrator has not advanced<br />the coherent update this reconcile. Populated whenever any advance<br />precondition is not met: PodGangs at the current InFlightEpochs not yet<br />reporting LastReady, subsumed pods still coming up, or an availability<br />budget preventing further takedown. Cleared once all preconditions hold. |  |  |


#### PodCliqueSetScalingProgress



PodCliqueSetScalingProgress records replica-index selections while their managed child resources converge to the desired scaling state.



_Appears in:_
- [PodCliqueSetStatus](#podcliquesetstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `scaleOutReplicaIndices` _integer array_ | ScaleOutReplicaIndices are replica indices selected for provisioning.<br />An index is added when allocated for scale-out and removed after all expected standalone PodCliques and<br />PodCliqueScalingGroups for it exist. Recording the index reserves it while provisioning is incomplete. |  |  |
| `scaleInReplicaIndices` _integer array_ | ScaleInReplicaIndices are replica indices selected for removal.<br />Availability-aware selection may add indices in any order rather than removing only the highest indices.<br />An index is removed after no managed child resources remain for it, preventing premature reuse during deletion. |  |  |


#### PodCliqueSetSpec



PodCliqueSetSpec defines the specification of a PodCliqueSet.



_Appears in:_
- [PodCliqueSet](#podcliqueset)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicas` _integer_ | Replicas is the number of desired replicas of the PodCliqueSet. | 0 |  |
| `updateStrategy` _[PodCliqueSetUpdateStrategy](#podcliquesetupdatestrategy)_ | UpdateStrategy defines the strategy for updating replicas when<br />templates change. This applies to both standalone PodCliques and<br />PodCliqueScalingGroups. |  |  |
| `revisionHistoryLimit` _integer_ | RevisionHistoryLimit is the maximum number of old ControllerRevisions to retain.<br />The revision matching spec.template does not count toward this limit and is not pruned.<br />Pruning pauses until all replicas are updated and available.<br />Defaults to 10. | 10 | Minimum: 0 <br /> |
| `template` _[PodCliqueSetTemplateSpec](#podcliquesettemplatespec)_ | Template describes the template spec for PodGangs that will be created in the PodCliqueSet. |  |  |


#### PodCliqueSetStatus



PodCliqueSetStatus defines the status of a PodCliqueSet.



_Appears in:_
- [PodCliqueSet](#podcliqueset)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `observedGeneration` _integer_ | ObservedGeneration is the most recent generation observed by the controller. |  |  |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#condition-v1-meta) array_ | Conditions represents the latest available observations of the PodCliqueSet by its controller. |  |  |
| `lastErrors` _[LastError](#lasterror) array_ | LastErrors captures the last errors observed by the controller when reconciling the PodCliqueSet. |  |  |
| `replicas` _integer_ | Replicas is the total number of PodCliqueSet replicas created. |  |  |
| `updatedReplicas` _integer_ | UpdatedReplicas is the number of replicas that have been updated to the desired revision of the PodCliqueSet. | 0 |  |
| `availableReplicas` _integer_ | AvailableReplicas is the number of PodCliqueSet replicas that are available.<br />A PodCliqueSet replica is considered available when all standalone PodCliques within that replica<br />have MinAvailableBreached condition = False AND all PodCliqueScalingGroups (PCSG) within that replica<br />have MinAvailableBreached condition = False. | 0 |  |
| `hpaPodSelector` _string_ | Selector is the label selector that determines which pods are part of the PodGang.<br />PodGang is a unit of scale and this selector is used by HPA to scale the PodGang based on metrics captured for<br />the pods that match this selector. |  |  |
| `podGangStatuses` _[PodGangStatus](#podgangstatus) array_ | PodGangStatuses captures the status for all the PodGang's that are part of the PodCliqueSet. |  |  |
| `currentGenerationHash` _string_ | CurrentGenerationHash is a hash value generated out of a collection of fields in a PodCliqueSet.<br />Since only a subset of fields is taken into account when generating the hash, not every change in the PodCliqueSetSpec will<br />be accounted for when generating this hash value. A field in PodCliqueSetSpec is included if a change to it triggers<br />a rolling recreate of PodCliques and/or PodCliqueScalingGroups.<br />Only if this value is not nil and the newly computed hash value is different from the persisted CurrentGenerationHash value<br />then an update needs to be triggered. |  |  |
| `appliedSchedulingConfigurationHash` _string_ | AppliedSchedulingConfigurationHash identifies the scheduling configuration<br />fully realized by all expected PodCliqueSet replicas. The scheduling<br />configuration currently comprises the effective MinAvailable values of all<br />PodClique templates and PodCliqueScalingGroup configs.<br />A nil value identifies an object created before scheduling-configuration<br />hashing was introduced. |  |  |
| `updateProgress` _[PodCliqueSetUpdateProgress](#podcliquesetupdateprogress)_ | UpdateProgress represents the progress of an update. |  |  |
| `scalingProgress` _[PodCliqueSetScalingProgress](#podcliquesetscalingprogress)_ | ScalingProgress records replica indices selected for scale-out or scale-in.<br />Availability-aware scale-in can remove replicas out of index order, so active replica indices may no longer<br />form the contiguous range [0, spec.replicas). Persisting selections ensures all components reconcile the same<br />sparse set of replica identities while scaling is in progress. It is nil when no scaling operation is in progress. |  |  |


#### PodCliqueSetTemplateSpec



PodCliqueSetTemplateSpec defines a template spec for a PodGang.
A PodGang does not have a RestartPolicy field because the restart policy is predefined:
If the number of pods in any of the cliques falls below the threshold, the entire PodGang will be restarted.
The threshold is determined by either:
- The value of "MinReplicas", if specified in the ScaleConfig of that clique, or
- The "Replicas" value of that clique



_Appears in:_
- [PodCliqueSetSpec](#podcliquesetspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cliques` _[PodCliqueTemplateSpec](#podcliquetemplatespec) array_ | Cliques is a slice of cliques that make up the PodGang. There should be at least one PodClique. |  | MinItems: 1 <br /> |
| `cliqueStartupType` _[CliqueStartupType](#cliquestartuptype)_ | StartupType defines the type of startup dependency amongst the cliques within a PodGang.<br />If it is not defined then default of CliqueStartupTypeAnyOrder is used. | CliqueStartupTypeAnyOrder | Enum: [CliqueStartupTypeAnyOrder CliqueStartupTypeInOrder CliqueStartupTypeExplicit] <br /> |
| `priorityClassName` _string_ | PriorityClassName is the name of the PriorityClass to be used for the PodCliqueSet.<br />If specified, indicates the priority of the PodCliqueSet. "system-node-critical" and<br />"system-cluster-critical" are two special keywords which indicate the<br />highest priorities with the former being the highest priority. Any other<br />name must be defined by creating a PriorityClass object with that name.<br />If not specified, the pod priority will be default or zero if there is no default. |  |  |
| `headlessServiceConfig` _[HeadlessServiceConfig](#headlessserviceconfig)_ | HeadlessServiceConfig defines the config options for the headless service.<br />If present, create headless service for each PodGang. |  |  |
| `topologyConstraint` _[TopologyConstraint](#topologyconstraint)_ | TopologyConstraint defines topology placement requirements for PodCliqueSet. |  |  |
| `terminationDelay` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | TerminationDelay is the delay after which the gang termination will be triggered.<br />A gang is a candidate for termination if number of running pods fall below a threshold for any PodClique.<br />If a PodGang remains a candidate past TerminationDelay then it will be terminated. This allows additional time<br />to the backend scheduler to re-schedule sufficient pods in the PodGang that will result in having the total number of<br />running pods go above the threshold.<br />Defaults to 4 hours. |  |  |
| `resourceClaimTemplates` _[ResourceClaimTemplateConfig](#resourceclaimtemplateconfig) array_ | ResourceClaimTemplates declares named ResourceClaimTemplateSpecs that can be<br />referenced by name from resourceSharing fields at any level in the hierarchy. |  |  |
| `resourceSharing` _[PCSResourceSharingSpec](#pcsresourcesharingspec) array_ | ResourceSharing defines shared ResourceClaims at the PCS level.<br />Each entry references a template (internal or external) and specifies a Scope:<br />  - AllReplicas: one RC for the entire PCS, shared across ALL pods in ALL replicas<br />  - PerReplica: one RC per PCS replica, shared across ALL pods in that replica<br />The optional Filter field controls which children receive the claims. |  |  |
| `podCliqueScalingGroups` _[PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig) array_ | PodCliqueScalingGroupConfigs is a list of scaling groups for the PodCliqueSet. |  |  |


#### PodCliqueSetUpdateProgress



PodCliqueSetUpdateProgress captures the progress of an update of the PodCliqueSet.



_Appears in:_
- [PodCliqueSetStatus](#podcliquesetstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `requiresReplicaRecreation` _boolean_ | RequiresReplicaRecreation indicates that this update must replace PodCliqueSet replicas instead of only executing<br />spec.updateStrategy. Grove sets this field when scheduling configuration changes and preserves it across superseding<br />updates until replica recreation completes. |  |  |
| `targetSchedulingConfigurationHash` _string_ | TargetSchedulingConfigurationHash identifies the scheduling configuration that this update must converge to.<br />On successful completion, it is copied to PodCliqueSetStatus.AppliedSchedulingConfigurationHash.<br />Older operators may omit this field during upgrades and downgrades. |  |  |
| `previousGenerationHash` _string_ | PreviousGenerationHash identifies the PodCliqueSet generation that was the update target immediately<br />before the current update was initialized. It distinguishes replicas that had converged to the previous target from<br />replicas that had not. |  |  |
| `updateStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateStartedAt is the time at which the update started for the PodCliqueSet. |  |  |
| `updateEndedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateEndedAt is the time at which Grove does not have any work pending to manifest the update.<br />For ordinary template-only updates, completion follows the configured update strategy:<br /> - For rolling update strategies where Grove handles the orchestration, it remains nil while the update<br />   is in progress and is set once Grove has updated all required child resources with the latest specification.<br /> - For the OnDelete strategy, it is set to the same time as UpdateStartedAt because Grove does not<br />   orchestrate replacement of existing Pods for an ordinary template-only update.<br />A scheduling-configuration change requires structural replica recreation regardless of the configured<br />strategy, including OnDelete. For such an update, this field remains nil until all required replacements<br />complete and Grove advances AppliedSchedulingConfigurationHash to TargetSchedulingConfigurationHash. |  |  |
| `updatedPodCliquesCount` _integer_ | UpdatedPodCliquesCount is the number of PodCliques that have been updated to the desired PodCliqueSet<br />generation hash. Recomputed each reconcile from child generation-hash labels. | 0 |  |
| `totalPodCliquesCount` _integer_ | TotalPodCliquesCount is the total number of PodCliques expected to exist for the PodCliqueSet at the<br />current spec. | 0 |  |
| `updatedPodCliqueScalingGroupsCount` _integer_ | UpdatedPodCliqueScalingGroupsCount is the number of PodCliqueScalingGroups that have been updated to the<br />desired PodCliqueSet generation hash. | 0 |  |
| `totalPodCliqueScalingGroupsCount` _integer_ | TotalPodCliqueScalingGroupsCount is the total number of PodCliqueScalingGroups expected to exist for the<br />PodCliqueSet at the current spec. | 0 |  |
| `currentlyUpdating` _[PodCliqueSetReplicaUpdateProgress](#podcliquesetreplicaupdateprogress) array_ | CurrentlyUpdating captures the progress of the PodCliqueSet replicas that are currently being updated.<br />For ordinary template-only updates, this field is populated only for rolling update strategies where<br />Grove handles the orchestration. It is not set for ordinary template-only updates under OnDelete.<br />Structural replica recreation populates this field regardless of the configured strategy, including OnDelete. |  |  |
| `inScopeStandalonePodCliques` _string array_ | InScopeStandalonePodCliques captures the names of standalone PodCliques whose pod template<br />changed and are therefore in scope for the current coherent update. It names what changed,<br />not what has finished updating. The set is preserved for the lifetime of the update and is<br />cleared when UpdateEndedAt is set. If another update lands while this coherent update is still<br />in progress, and it changes a different set of components, those component names are merged into<br />this set rather than replacing it, so no in-flight component's update is dropped. Only populated<br />for the Coherent strategy. |  |  |
| `inScopePodCliqueScalingGroups` _string array_ | InScopePodCliqueScalingGroups captures the config names of PodCliqueScalingGroups that had at<br />least one constituent PodClique whose pod template changed and are therefore in scope for the<br />current coherent update. It names what changed, not what has finished updating. The set is<br />preserved for the lifetime of the update and is cleared when UpdateEndedAt is set. If another<br />update lands while this coherent update is still in progress, and it changes a different set of<br />components, those config names are merged into this set rather than replacing it, so no<br />in-flight component's update is dropped. Only populated for the Coherent strategy. |  |  |


#### PodCliqueSetUpdateStrategy



PodCliqueSetUpdateStrategy defines the update strategy for a PodCliqueSet.



_Appears in:_
- [PodCliqueSetSpec](#podcliquesetspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `type` _[UpdateStrategyType](#updatestrategytype)_ | Type indicates the type of update strategy.<br />This strategy applies uniformly to both standalone PodCliques and<br />PodCliqueScalingGroups within the PodCliqueSet.<br />Default is RollingRecreate. | RollingRecreate | Enum: [Coherent RollingRecreate OnDelete] <br /> |


#### PodCliqueSpec



PodCliqueSpec defines the specification of a PodClique.



_Appears in:_
- [PodClique](#podclique)
- [PodCliqueTemplateSpec](#podcliquetemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `snapshot` _[PodCliqueSnapshot](#podcliquesnapshot)_ | Snapshot selects the containers to capture in each Pod. For a scaling group member,<br />it participates in the group's snapshot. For a standalone clique, it enables snapshotting. |  |  |
| `roleName` _string_ | RoleName is the name of the role that this PodClique will assume. |  |  |
| `podSpec` _[PodSpec](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#podspec-v1-core)_ | Spec is the spec of the pods in the clique. |  |  |
| `replicas` _integer_ | Replicas is the number of replicas of the pods in the clique. It cannot be less than 1.<br />In a PodCliqueSet clique template, a change applies only to PodCliques created from now on;<br />existing ones must be scaled directly with kubectl scale pclq. |  |  |
| `minAvailable` _integer_ | MinAvailable serves two purposes:<br />1. It defines the minimum number of pods that are guaranteed to be gang scheduled.<br />2. It defines the minimum requirement of available pods in a PodClique. Violation of this threshold will result<br />in termination of the PodGang that it belongs to.<br />If MinAvailable is not set, then it defaults to 1. | 1 |  |
| `startsAfter` _string array_ | StartsAfter provides you a way to explicitly define the startup dependencies amongst cliques.<br />If CliqueStartupType in PodGang has been set to 'CliqueStartupTypeExplicit', then to create an ordered start<br />amongst PodClique's StartsAfter can be used. A forest of DAG's can be defined to model any start order dependencies.<br />If there are more than one PodClique's defined and StartsAfter is not set for any of them, then their startup order<br />is random at best and must not be relied upon.<br />Validations:<br />1. If a StartsAfter has been defined and one or more cycles are detected in DAG's then it will be flagged as validation error.<br />2. If StartsAfter is defined and does not identify any PodClique then it will be flagged as a validation error. |  |  |
| `autoScalingConfig` _[AutoScalingConfig](#autoscalingconfig)_ | ScaleConfig is the horizontal pod autoscaler configuration for a PodClique. |  |  |


#### PodCliqueStatus



PodCliqueStatus defines the status of a PodClique.



_Appears in:_
- [PodClique](#podclique)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `observedGeneration` _integer_ | ObservedGeneration is the most recent generation observed by the controller. |  |  |
| `lastErrors` _[LastError](#lasterror) array_ | LastErrors captures the last errors observed by the controller when reconciling the PodClique. |  |  |
| `replicas` _integer_ | Replicas is the total number of non-terminated Pods targeted by this PodClique. |  |  |
| `readyReplicas` _integer_ | ReadyReplicas is the number of ready Pods targeted by this PodClique. | 0 |  |
| `updatedReplicas` _integer_ | UpdatedReplicas is the number of Pods that have been updated and are at the desired revision of the PodClique. | 0 |  |
| `scheduleGatedReplicas` _integer_ | ScheduleGatedReplicas is the number of Pods that have been created with one or more scheduling gate(s) set.<br />Sum of ReadyReplicas and ScheduleGatedReplicas will always be <= Replicas. | 0 |  |
| `scheduledReplicas` _integer_ | ScheduledReplicas is the number of Pods that have been scheduled by the backend scheduler. | 0 |  |
| `lastScheduled` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | LastScheduled is the time at which the PodCliqueScheduled condition most recently became True.<br />It is nil until the PodClique is first scheduled and is never reset to nil once set. If the<br />PodClique later drops below its scheduled count and is then scheduled again, this advances to<br />the time of that later transition. |  |  |
| `hpaPodSelector` _string_ | Selector is the label selector that determines which pods are part of the PodClique.<br />PodClique is a unit of scale and this selector is used by HPA to scale the PodClique based on metrics captured<br />for the pods that match this selector. |  |  |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#condition-v1-meta) array_ | Conditions represents the latest available observations of the clique by its controller. |  |  |
| `currentPodCliqueSetGenerationHash` _string_ | CurrentPodCliqueSetGenerationHash establishes a correlation to PodCliqueSet generation hash indicating<br />that the spec of the PodCliqueSet at this generation is fully realized in the PodClique. |  |  |
| `currentPodTemplateHash` _string_ | CurrentPodTemplateHash establishes a correlation to PodClique template hash indicating<br />that the spec of the PodClique at this template hash is fully realized in the PodClique. |  |  |
| `updateProgress` _[PodCliqueUpdateProgress](#podcliqueupdateprogress)_ | UpdateProgress provides details about the ongoing update of the PodClique. |  |  |


#### PodCliqueTemplateSpec



PodCliqueTemplateSpec defines a template spec for a PodClique.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name must be unique within a PodCliqueSet and is used to denote a role.<br />Once set it cannot be updated.<br />More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names#names |  |  |
| `labels` _object (keys:string, values:string)_ | Labels is a map of string keys and values that can be used to organize and categorize<br />(scope and select) objects. May match selectors of replication controllers<br />and services.<br />More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/labels |  |  |
| `annotations` _object (keys:string, values:string)_ | Annotations is an unstructured key value map stored with a resource that may be<br />set by external tools to store and retrieve arbitrary metadata. They are not<br />queryable and should be preserved when modifying objects.<br />More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/annotations |  |  |
| `topologyConstraint` _[TopologyConstraint](#topologyconstraint)_ | TopologyConstraint defines topology placement requirements for PodClique.<br />Must be equal to or stricter than parent resource constraints. |  |  |
| `resourceSharing` _[ResourceSharingSpec](#resourcesharingspec) array_ | ResourceSharing defines shared ResourceClaims for this PodClique.<br />Each entry references a template (internal or external) and specifies a Scope:<br />  - AllReplicas: one RC per PCLQ, shared by all replica pods<br />  - PerReplica: one RC per PCLQ replica, shared by all pods within that replica<br />This is distinct from adding ResourceClaimTemplate inside<br />Spec.PodSpec.ResourceClaims[x].ResourceClaimTemplateName, which creates a unique<br />ResourceClaim for each pod.<br />PCLQs have no children to filter, so no Filter field is available. |  |  |
| `rollingUpdate` _[RollingUpdateConfiguration](#rollingupdateconfiguration)_ | RollingUpdate is the per-component update configuration for this PodClique. It applies only to<br />a standalone PodClique. Setting it on a PodCliqueTemplateSpec whose Name appears in any<br />PodCliqueScalingGroupConfig.CliqueNames (a PCSG-owned PodClique) is not allowed and is rejected<br />by the PodCliqueSet validating webhook. A PCSG-owned PodClique is instead governed by the<br />owning PodCliqueScalingGroup's RollingUpdate. |  |  |
| `spec` _[PodCliqueSpec](#podcliquespec)_ | Specification of the desired behavior of a PodClique.<br />More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#spec-and-status |  |  |


#### PodCliqueUpdateProgress



PodCliqueUpdateProgress provides details about the ongoing update of the PodClique.



_Appears in:_
- [PodCliqueStatus](#podcliquestatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `updateStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateStartedAt is the time at which the update started. |  |  |
| `updateEndedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateEndedAt is the time at which Grove does not have any work pending to manifest the update according to the<br />configured update strategy. For rolling update strategies where Grove handles the orchestration, while the update is<br />still in progress it will be nil, and will be set once the update finishes where all Pods are replaced by Grove with<br />the latest specification. For the OnDelete strategy, it is set to the same time as UpdateStartedAt, which implies<br />that there is no work pending on Grove. As can be observed with the OnDelete strategy, UpdateEndedAt being set does<br />not necessarily mean that all Pods are running with the latest specifications. |  |  |
| `lastProgressedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | LastProgressedAt is the time at which the rolling update last made progress, meaning the number of<br />updated replicas increased. The ProgressDeadline is measured from it, and it is nil while no update is in<br />progress. |  |  |
| `podCliqueSetGenerationHash` _string_ | PodCliqueSetGenerationHash is the generation hash corresponding to the latest PodCliqueSet spec that this<br />PodClique should converge to. PodCliqueStatus.CurrentPodCliqueSetGenerationHash is set to this hash once<br />UpdateEndedAt is set, which marks the end of the update. |  |  |
| `podTemplateHash` _string_ | PodTemplateHash is the template hash of the PodClique that the Pods of this PodClique should converge to.<br />This hash is used to segregate Pods which are up to date with the specification, and ones which are outdated for<br />preferential deletions in rolling update strategies, and in all strategies for scale-ins.<br />PodCliqueStatus.PodTemplateHash is set to this hash once UpdateEndedAt is set, which marks the end of the update. |  |  |
| `updatedScheduledReplicas` _integer_ | UpdatedScheduledReplicas is the number of Pods at PodTemplateHash (the target hash of this update) that<br />have been scheduled. It is maintained only while the update is in progress. The coherent update engine<br />reads it to confirm that Pods subsumed in the current sub-step are placed before the next sub-step takes<br />more Pods down, since MaxUnavailable rather than readiness bounds availability. Once UpdateEndedAt is<br />set it carries no further meaning. |  |  |


#### PodGangEntry



PodGangEntry describes one scheduling batch, identified by its epoch, that materializes into one
or more PodGangs. An Anchor entry materializes into a single anchor PodGang; a Tail or ScaleOut
entry materializes into one PodGang per (PodCliqueScalingGroup, replica index) it carries.



_Appears in:_
- [PodGangMapSpec](#podgangmapspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `epoch` _string_ | Epoch is the identity of this entry and the group of PodGangs materialized from it. It serves<br />two purposes.<br />  - Identity: it is unique across entries within a PodGangMap and is the listMapKey. Every<br />    PodGang materialized from this entry carries it as the grove.io/epoch label, so those<br />    PodGangs are grouped by it.<br />  - Ordering: DependsOn references epochs, and comparing epochs orders entries so scheduling<br />    dependencies can be expressed and the most recent anchor found.<br />The value is a monotonic unix-nano integer used only as a distinct, orderable key. It is not<br />interpreted as a wall-clock time. |  |  |
| `podCliqueSetGenerationHash` _string_ | PodCliqueSetGenerationHash is the PodCliqueSet generation hash that pods in this PodGang<br />must match. Used by PodClique and PodCliqueScalingGroup reconcilers to create pods at the<br />correct spec version and to distinguish old pods from new pods during a coherent update. |  |  |
| `role` _[PodGangEntryRole](#podgangentryrole)_ | Role classifies this entry as anchor, tail or scale-out.<br />See PodGangEntryRole for the meaning of each value. |  | Enum: [Anchor Tail ScaleOut] <br /> |
| `podCliques` _object (keys:string, values:integer)_ | PodCliques maps standalone PodClique name to the number of pods that belong to this PodGang.<br />Only standalone PodCliques (not owned by a PodCliqueScalingGroup) are listed here.<br />PodCliques owned by a PodCliqueScalingGroup derive their PodGang association via<br />PCSGReplicaIndices below. |  |  |
| `pcsgReplicaIndices` _object (keys:string, values:integer array)_ | PCSGReplicaIndices maps a PodCliqueScalingGroup config name to the PCSG replica indices this<br />entry carries. For a non-anchor entry the PodGang materializer expands these into one PodGang<br />per index. Indices are stable identities that survive entry reshuffles, so a PodClique<br />reconciler for a PodCliqueScalingGroup-owned PodClique can find its target PodGang by looking<br />up its replica index here. |  |  |
| `dependsOn` _string array_ | DependsOn lists the epochs whose PodGangs must be scheduled before this entry's PodGang<br />becomes eligible for scheduling. An empty DependsOn means the entry has no scheduling<br />dependency and its PodGang is eligible for scheduling immediately. |  |  |


#### PodGangEntryRole

_Underlying type:_ _string_

PodGangEntryRole classifies the role a PodGangMap entry plays in a PodCliqueSet replica.

_Validation:_
- Enum: [Anchor Tail ScaleOut]

_Appears in:_
- [PodGangEntry](#podgangentry)

| Field | Description |
| --- | --- |
| `Anchor` | PodGangEntryRoleAnchor marks the entry that carries the MinAvailable replicas.<br />It holds every standalone PodClique and each PodCliqueScalingGroup's MinAvailable replicas.<br />It materializes into a single PodGang.<br /> |
| `Tail` | PodGangEntryRoleTail marks a non-anchor entry that holds a PodCliqueScalingGroup's replica<br />indices above MinAvailable, as declared by the template. It materializes into one PodGang per<br />replica index.<br /> |
| `ScaleOut` | PodGangEntryRoleScaleOut marks the entry that holds PodCliqueScalingGroup replicas added by a<br />steady-state scale-out beyond the template. It materializes into one PodGang per replica index.<br />The entry is created for every PodCliqueSet that has a PodCliqueScalingGroup, starting empty, and<br />is kept while its DependsOn anchor is non-empty and carries the same generation hash. An empty<br />ScaleOut advances with its anchor without changing its epoch or dependency. It offers a stable<br />scale-out epoch that downstream reconcilers use when independently constructing PodGang names.<br /> |


#### PodGangMap



PodGangMap is the desired-state mapping between PodGangs and their constituent
PodClique and PodCliqueScalingGroup pod counts for a single PodCliqueSet replica.
One PodGangMap resource exists per PodCliqueSet replica, named <pcs-name>-<pcs-replica-index>.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1alpha1` | | |
| `kind` _string_ | `PodGangMap` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[PodGangMapSpec](#podgangmapspec)_ | Spec defines the desired PodGang-to-pod-count mapping for a PodCliqueSet replica. |  |  |


#### PodGangMapSpec



PodGangMapSpec defines the desired PodGang composition for a PodCliqueSet replica.



_Appears in:_
- [PodGangMap](#podgangmap)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `podCliqueSetReplicaIndex` _integer_ | PodCliqueSetReplicaIndex is the index of the PodCliqueSet replica this map belongs to. |  |  |
| `entries` _[PodGangEntry](#podgangentry) array_ | Entries is the ordered list of desired PodGang entries for this PodCliqueSet replica. An Anchor<br />entry materializes into one PodGang. A Tail or ScaleOut entry materializes into one PodGang per<br />PodCliqueScalingGroup replica index it carries. |  |  |


#### PodGangPhase

_Underlying type:_ _string_

PodGangPhase represents the phase of a PodGang.

_Validation:_
- Enum: [Pending Starting Running Failed Succeeded]

_Appears in:_
- [PodGangStatus](#podgangstatus)

| Field | Description |
| --- | --- |
| `Pending` | PodGangPending indicates that the pods in a PodGang have not yet been taken up for scheduling.<br /> |
| `Starting` | PodGangStarting indicates that the pods are bound to nodes by the scheduler and are starting.<br /> |
| `Running` | PodGangRunning indicates that the all the pods in a PodGang are running.<br /> |
| `Failed` | PodGangFailed indicates that one or more pods in a PodGang have failed.<br />This is a terminal state and is typically used for batch jobs.<br /> |
| `Succeeded` | PodGangSucceeded indicates that all the pods in a PodGang have succeeded.<br />This is a terminal state and is typically used for batch jobs.<br /> |


#### PodGangStatus



PodGangStatus defines the status of a PodGang.



_Appears in:_
- [PodCliqueSetStatus](#podcliquesetstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name is the name of the PodGang. |  |  |
| `phase` _[PodGangPhase](#podgangphase)_ | Phase is the current phase of the PodGang. |  | Enum: [Pending Starting Running Failed Succeeded] <br /> |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#condition-v1-meta) array_ | Conditions represents the latest available observations of the PodGang by its controller. |  |  |


#### ResourceClaimTemplateConfig



ResourceClaimTemplateConfig defines a named ResourceClaimTemplateSpec that can be
referenced by ResourceSharingSpec entries in resourceSharing fields.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name is a unique identifier for this template within the PodCliqueSet. |  |  |
| `templateSpec` _[ResourceClaimTemplateSpec](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#resourceclaimtemplatespec-v1-resource)_ | TemplateSpec is the ResourceClaimTemplate spec used to create ResourceClaim objects. |  |  |


#### ResourceSharingScope

_Underlying type:_ _string_

ResourceSharingScope defines the sharing scope for resource claims.

_Validation:_
- Enum: [AllReplicas PerReplica]

_Appears in:_
- [PCSGResourceSharingSpec](#pcsgresourcesharingspec)
- [PCSResourceSharingSpec](#pcsresourcesharingspec)
- [ResourceSharingSpec](#resourcesharingspec)

| Field | Description |
| --- | --- |
| `AllReplicas` | ResourceSharingScopeAllReplicas creates one ResourceClaim per instance of the owning<br />resource (PCS, PCLQ, or PCSG), shared across all replicas and pods within that instance.<br /> |
| `PerReplica` | ResourceSharingScopePerReplica creates one ResourceClaim per replica, shared<br />across all pods within that replica.<br /> |


#### ResourceSharingSpec



ResourceSharingSpec contains the common fields shared by all levels of
resource sharing (PCS, PCSG, PCLQ). It is used directly for PCLQ-level
resource sharing where no filter is needed.



_Appears in:_
- [PCSGResourceSharingSpec](#pcsgresourcesharingspec)
- [PCSResourceSharingSpec](#pcsresourcesharingspec)
- [PodCliqueTemplateSpec](#podcliquetemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the referenced template. Resolved by first looking up<br />PodCliqueSetTemplateSpec.ResourceClaimTemplates; if no match is found,<br />the operator looks for a Kubernetes ResourceClaimTemplate object in the<br />target namespace. Internal templates shadow external ones with the same name. |  |  |
| `namespace` _string_ | Namespace of the external ResourceClaimTemplate. When set, the name is<br />resolved as an external Kubernetes ResourceClaimTemplate in the given<br />namespace. When empty, defaults to the PCS namespace during resolution. |  |  |
| `scope` _[ResourceSharingScope](#resourcesharingscope)_ | Scope determines the sharing granularity for the ResourceClaims created from<br />this template. |  | Enum: [AllReplicas PerReplica] <br /> |


#### RollingUpdateConfiguration



RollingUpdateConfiguration carries per-component knobs for a rolling update. It attaches to each
standalone PodCliqueTemplateSpec and to each PodCliqueScalingGroupConfig, keeping the
configuration next to the component it governs. These knobs are per-component because components
differ in how much disruption they tolerate and how long they take to make progress, so a single
PodCliqueSet-wide value cannot express them. The configuration is strategy-agnostic. It governs
the RollingRecreate strategy today and is reused by the Coherent strategy. It does not apply to
the OnDelete strategy, where the PodCliqueSet validating webhook rejects it if set. Defaulting
never clears it, so removing it when switching to OnDelete is left to the consumer.



_Appears in:_
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)
- [PodCliqueTemplateSpec](#podcliquetemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `maxUnavailable` _integer_ | MaxUnavailable is the maximum number of replicas of a resource that may be unavailable<br />at any moment during an update, measured against the desired replica count.<br />When omitted, this field remains unset in the resource. The operator resolves its<br />effective value at runtime:<br />  - RollingRecreate: 1.<br />  - Coherent: the component's minAvailable.<br />A stored value takes precedence, including defaults persisted by older webhooks.<br />Grove cannot distinguish those defaults from user-configured values. Remove the<br />stored value to use the runtime default.<br />Validation:<br />  - When set, must be greater than 0.<br />  - Coherent: must not be less than the component's minAvailable.<br />  - OnDelete: RollingUpdate must not be set. The PodCliqueSet validating webhook rejects a<br />    RollingUpdateConfiguration on any component when the strategy is OnDelete. |  |  |
| `progressDeadline` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | ProgressDeadline tracks the progress of this component's rolling update. If the component,<br />a PodClique or a PodCliqueScalingGroup, shows no observable progress within this duration, the<br />breach is reported through the UpdateInProgress condition, whose Status is set to Unknown with<br />reason ProgressDeadlineExceeded. If nil, this component does not report progress-deadline<br />breaches and its update can wait indefinitely for progress. |  |  |


#### SchedulerTopologyBinding



SchedulerTopologyBinding identifies the topology resource through which a
scheduler backend is bound to this ClusterTopologyBinding.



_Appears in:_
- [ClusterTopologyBindingSpec](#clustertopologybindingspec)
- [SchedulerTopologyStatus](#schedulertopologystatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `schedulerName` _string_ | SchedulerName is the name of the scheduler backend (e.g., "kai-scheduler"). |  | Required: \{\} <br /> |
| `topologyReference` _string_ | TopologyReference is the name of the backend-specific topology resource<br />bound to this ClusterTopologyBinding. |  | Required: \{\} <br /> |


#### SchedulerTopologyStatus



SchedulerTopologyStatus reports whether a scheduler backend's bound topology
resource matches this ClusterTopologyBinding.



_Appears in:_
- [ClusterTopologyBindingStatus](#clustertopologybindingstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `schedulerName` _string_ | SchedulerName is the name of the scheduler backend (e.g., "kai-scheduler"). |  | Required: \{\} <br /> |
| `topologyReference` _string_ | TopologyReference is the name of the backend-specific topology resource<br />bound to this ClusterTopologyBinding. |  | Required: \{\} <br /> |
| `inSync` _boolean_ | InSync is true when the scheduler backend topology levels match the ClusterTopologyBinding levels. |  |  |
| `schedulerBackendTopologyObservedGeneration` _integer_ | SchedulerBackendTopologyObservedGeneration is the generation of the backend topology<br />resource that was last compared. Zero if the resource was not found. |  |  |
| `message` _string_ | Message provides detail when InSync is false. |  |  |


#### TopologyConstraint



TopologyConstraint defines topology placement requirements.



_Appears in:_
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)
- [PodCliqueTemplateSpec](#podcliquetemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `topologyName` _string_ | TopologyName is the name of the ClusterTopologyBinding resource to use for topology-aware scheduling.<br />Setting TopologyName may be optional if the name can be inherited from a higher level scope.<br />When TopologyName is specified at a PCS/PCSG/PCLQ resource constraint, it will also be inherited<br />as the default ClusterTopologyBinding name on all sub-resources, unless overridden by another TopologyName<br />at a sub-resource.<br />For example, setting TopologyName at a PCS level makes it optional for child PCSG or PCLQ levels<br />when the sub-resources reuse the same ClusterTopologyBinding.<br />Immutable after creation. |  |  |
| `pack` _[TopologyPackConstraint](#topologypackconstraint)_ | Pack specifies topology packing constraints for each replica of the resource. |  |  |
| `packDomain` _[TopologyDomain](#topologydomain)_ | PackDomain specifies the required topology domain using the legacy field name.<br />Controls placement constraint for EACH individual replica instance.<br />Must reference a domain in the topology levels defined in the ClusterTopologyBinding named by TopologyName.<br />Example: "rack" means each replica independently placed within one rack.<br />Note: Does NOT constrain all replicas to the same rack together.<br />Different replicas can be in different topology domains.<br />Deprecated: use Pack.RequiredDomain. |  | MaxLength: 63 <br />MinLength: 1 <br />Pattern: `^[a-z][a-z0-9-]*$` <br /> |


#### TopologyDomain

_Underlying type:_ _string_

TopologyDomain is the Grove-facing identifier for a topology level in the
source-of-truth hierarchy.

_Validation:_
- MaxLength: 63
- MinLength: 1
- Pattern: `^[a-z][a-z0-9-]*$`

_Appears in:_
- [TopologyConstraint](#topologyconstraint)
- [TopologyLevel](#topologylevel)
- [TopologyPackConstraint](#topologypackconstraint)

| Field | Description |
| --- | --- |
| `region` | TopologyDomainRegion represents the region level in the topology hierarchy.<br /> |
| `zone` | TopologyDomainZone represents the zone level in the topology hierarchy.<br /> |
| `datacenter` | TopologyDomainDataCenter represents the datacenter level in the topology hierarchy.<br /> |
| `block` | TopologyDomainBlock represents the block level in the topology hierarchy.<br /> |
| `rack` | TopologyDomainRack represents the rack level in the topology hierarchy.<br /> |
| `host` | TopologyDomainHost represents the host level in the topology hierarchy.<br /> |
| `numa` | TopologyDomainNuma represents the numa level in the topology hierarchy.<br /> |


#### TopologyLevel



TopologyLevel defines one level in Grove's source-of-truth topology hierarchy.
Each level maps a Grove topology domain to the node label key that a backend
topology representation should use for that level.



_Appears in:_
- [ClusterTopologyBindingSpec](#clustertopologybindingspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `domain` _[TopologyDomain](#topologydomain)_ | Domain is a platform provider-agnostic level identifier. |  | MaxLength: 63 <br />MinLength: 1 <br />Pattern: `^[a-z][a-z0-9-]*$` <br />Required: \{\} <br /> |
| `key` _string_ | Key is the node label key that identifies this topology domain.<br />Must be a valid Kubernetes label key (qualified name).<br />Examples: "topology.kubernetes.io/zone", "kubernetes.io/hostname" |  | MaxLength: 63 <br />MinLength: 1 <br />Pattern: `^(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9]/)?([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9]$` <br />Required: \{\} <br /> |


#### TopologyPackConstraint



TopologyPackConstraint defines topology pack placement requirements.



_Appears in:_
- [TopologyConstraint](#topologyconstraint)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `required` _[TopologyDomain](#topologydomain)_ | RequiredDomain specifies the required topology packing constraint of each replica of the resource.<br />The workload will not be scheduled if this constraint cannot be satisfied.<br />Must reference a domain in the topology levels defined in the selected ClusterTopologyBinding. |  | MaxLength: 63 <br />MinLength: 1 <br />Pattern: `^[a-z][a-z0-9-]*$` <br /> |
| `preferred` _[TopologyDomain](#topologydomain)_ | PreferredDomain specifies a preferred best-effort topology domain.<br />If the constraint cannot be satisfied, the workload is scheduled anyway. |  | MaxLength: 63 <br />MinLength: 1 <br />Pattern: `^[a-z][a-z0-9-]*$` <br /> |


#### UpdateStrategyType

_Underlying type:_ _string_

UpdateStrategyType defines the type of update strategy for PodCliqueSet.

_Validation:_
- Enum: [Coherent RollingRecreate OnDelete]

_Appears in:_
- [PodCliqueSetUpdateStrategy](#podcliquesetupdatestrategy)

| Field | Description |
| --- | --- |
| `Coherent` | CoherentStrategy indicates that replicas will be updated in Minimal Viable Units —<br />MinAvailable replicas of each updated standalone PodClique plus MinAvailable replicas of each<br />updated PodCliqueScalingGroup — scheduled atomically as a new PodGang. This guarantees<br />that pods forming a minimum-viable serving unit are always version-compatible.<br /> |
| `RollingRecreate` | RollingRecreateStrategy indicates that replicas will be progressively<br />deleted and recreated one at a time, when templates change. This applies to<br />both pods (for standalone PodCliques) and replicas of PodCliqueScalingGroups.<br />RollingRecreateStrategy qualifies as a rolling update strategy in Grove since<br />it handles the orchestration entirely by itself.<br />This is the default update strategy.<br /> |
| `OnDelete` | OnDeleteStrategy indicates that replicas will only be updated when<br />they are manually deleted. Changes to templates do not automatically<br />trigger replica deletions.<br /> |



## grove.io/v1beta1


### Resource Types
- [ClusterTopologyBinding](#clustertopologybinding)
- [PodClique](#podclique)
- [PodCliqueScalingGroup](#podcliquescalinggroup)
- [PodCliqueSet](#podcliqueset)
- [PodGangMap](#podgangmap)



#### AutoScalingConfig



AutoScalingConfig defines the configuration for the horizontal pod autoscaler.



_Appears in:_
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)
- [PodCliqueSpec](#podcliquespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `minReplicas` _integer_ | MinReplicas is the lower limit for the number of replicas for the target resource.<br />It will be used by the horizontal pod autoscaler to determine the minimum number of replicas to scale-in to.<br />If not specified, it defaults to the MinAvailable of the PodClique or PodCliqueScalingGroup, or to 0 if MinAvailable is not set. |  |  |
| `maxReplicas` _integer_ | maxReplicas is the upper limit for the number of replicas to which the autoscaler can scale up.<br />It cannot be less that minReplicas. |  |  |
| `metrics` _[MetricSpec](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#metricspec-v2-autoscaling) array_ | Metrics contains the specifications for which to use to calculate the<br />desired replica count (the maximum replica count across all metrics will<br />be used).  The desired replica count is calculated multiplying the<br />ratio between the target value and the current value by the current<br />number of pods.  Ergo, metrics used must decrease as the pod count is<br />increased, and vice versa.  See the individual metric source types for<br />more information about how each type of metric must respond.<br />If not set, the default metric will be set to 80% average CPU utilization. |  |  |


#### CliqueStartupType

_Underlying type:_ _string_

CliqueStartupType defines the order in which each PodClique is started.

_Validation:_
- Enum: [CliqueStartupTypeAnyOrder CliqueStartupTypeInOrder CliqueStartupTypeExplicit]

_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description |
| --- | --- |
| `CliqueStartupTypeAnyOrder` | CliqueStartupTypeAnyOrder defines that the cliques can be started in any order. This allows for concurrent starts of cliques.<br />This is the default CliqueStartupType.<br /> |
| `CliqueStartupTypeInOrder` | CliqueStartupTypeInOrder defines that the cliques should be started in the order they are defined in the PodGang Cliques slice.<br /> |
| `CliqueStartupTypeExplicit` | CliqueStartupTypeExplicit defines that the cliques should be started after the cliques defined in PodClique.StartsAfter have started.<br /> |


#### ClusterTopologyBinding



ClusterTopologyBinding defines Grove's source-of-truth topology hierarchy and how it
binds to topology resources used by topology-aware scheduler backends.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1beta1` | | |
| `kind` _string_ | `ClusterTopologyBinding` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[ClusterTopologyBindingSpec](#clustertopologybindingspec)_ | Spec defines the source-of-truth topology hierarchy and backend binding configuration. |  |  |
| `status` _[ClusterTopologyBindingStatus](#clustertopologybindingstatus)_ | Status reports the observed state of backend topology bindings derived from this resource. |  |  |


#### ClusterTopologyBindingSpec



ClusterTopologyBindingSpec defines the desired topology hierarchy and backend binding behavior.



_Appears in:_
- [ClusterTopologyBinding](#clustertopologybinding)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `levels` _[TopologyLevel](#topologylevel) array_ | Levels is the source-of-truth ordered topology hierarchy, from broadest to<br />narrowest scope, that Grove exposes to workloads and uses when reconciling<br />backend-specific topology resources.<br />Uniqueness of domain and key is enforced by the ClusterTopologyBinding validating webhook. |  | MinItems: 1 <br /> |
| `schedulerTopologyBindings` _[SchedulerTopologyBinding](#schedulertopologybinding) array_ | SchedulerTopologyBindings declares how this ClusterTopologyBinding maps to<br />each scheduler backend's topology resource.<br />For each enabled TopologyAwareBackend, the operator checks whether an<br />entry for that backend exists in this list:<br />- If absent: the operator creates and manages the backend topology resource from Levels.<br />- If present: the named backend topology resource is treated as externally<br />  managed, and the operator only checks it for drift against Levels. |  |  |


#### ClusterTopologyBindingStatus



ClusterTopologyBindingStatus defines the observed state of backend topology bindings
for this ClusterTopologyBinding.



_Appears in:_
- [ClusterTopologyBinding](#clustertopologybinding)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `observedGeneration` _integer_ | ObservedGeneration is the most recent generation observed by the controller. |  |  |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#condition-v1-meta) array_ | Conditions represents the latest available observations of the ClusterTopologyBinding. |  |  |
| `schedulerTopologyStatuses` _[SchedulerTopologyStatus](#schedulertopologystatus) array_ | SchedulerTopologyStatuses reports whether each scheduler backend's topology<br />resource is in sync with this ClusterTopologyBinding. |  |  |


#### ErrorCode

_Underlying type:_ _string_

ErrorCode is a custom error code that uniquely identifies an error.



_Appears in:_
- [LastError](#lasterror)



#### HeadlessServiceConfig



HeadlessServiceConfig defines the config options for the headless service.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `publishNotReadyAddresses` _boolean_ | PublishNotReadyAddresses if set to true will publish the DNS records of pods even if the pods are not ready.<br /> if not set, it defaults to true. | true |  |


#### LastError



LastError captures the last error observed by the controller when reconciling an object.



_Appears in:_
- [PodCliqueScalingGroupStatus](#podcliquescalinggroupstatus)
- [PodCliqueSetStatus](#podcliquesetstatus)
- [PodCliqueStatus](#podcliquestatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `code` _[ErrorCode](#errorcode)_ | Code is the error code that uniquely identifies the error. |  |  |
| `description` _string_ | Description is a human-readable description of the error. |  |  |
| `observedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | ObservedAt is the time at which the error was observed. |  |  |


#### PCSGResourceSharingFilter



PCSGResourceSharingFilter controls which child PodCliques of a PCSG receive the ResourceClaims.



_Appears in:_
- [PCSGResourceSharingSpec](#pcsgresourcesharingspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `childCliqueNames` _string array_ | ChildCliqueNames limits distribution to the named child PodCliques within this scaling group. |  |  |


#### PCSGResourceSharingSpec



PCSGResourceSharingSpec defines resource sharing at the PCSG level. The filter
can only target child PodCliques within the scaling group.



_Appears in:_
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the referenced template. Resolved by first looking up<br />PodCliqueSetTemplateSpec.ResourceClaimTemplates; if no match is found,<br />the operator looks for a Kubernetes ResourceClaimTemplate object in the<br />target namespace. Internal templates shadow external ones with the same name. |  |  |
| `namespace` _string_ | Namespace of the external ResourceClaimTemplate. When set, the name is<br />resolved as an external Kubernetes ResourceClaimTemplate in the given<br />namespace. When empty, defaults to the PCS namespace during resolution. |  |  |
| `scope` _[ResourceSharingScope](#resourcesharingscope)_ | Scope determines the sharing granularity for the ResourceClaims created from<br />this template. |  | Enum: [AllReplicas PerReplica] <br /> |
| `filter` _[PCSGResourceSharingFilter](#pcsgresourcesharingfilter)_ | Filter narrows the scope by restricting which child PodCliques receive<br />the ResourceClaims. If absent, all PodCliques in the group receive them. |  |  |


#### PCSResourceSharingFilter



PCSResourceSharingFilter controls which children of a PCS receive the ResourceClaims.



_Appears in:_
- [PCSResourceSharingSpec](#pcsresourcesharingspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `childCliqueNames` _string array_ | ChildCliqueNames limits distribution to the named immediate child PodCliques. |  |  |
| `childScalingGroupNames` _string array_ | ChildScalingGroupNames limits distribution to the named immediate child PodCliqueScalingGroups. |  |  |


#### PCSResourceSharingSpec



PCSResourceSharingSpec defines resource sharing at the PCS level. The filter
can target both child PodCliques and child PodCliqueScalingGroups.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the referenced template. Resolved by first looking up<br />PodCliqueSetTemplateSpec.ResourceClaimTemplates; if no match is found,<br />the operator looks for a Kubernetes ResourceClaimTemplate object in the<br />target namespace. Internal templates shadow external ones with the same name. |  |  |
| `namespace` _string_ | Namespace of the external ResourceClaimTemplate. When set, the name is<br />resolved as an external Kubernetes ResourceClaimTemplate in the given<br />namespace. When empty, defaults to the PCS namespace during resolution. |  |  |
| `scope` _[ResourceSharingScope](#resourcesharingscope)_ | Scope determines the sharing granularity for the ResourceClaims created from<br />this template. |  | Enum: [AllReplicas PerReplica] <br /> |
| `filter` _[PCSResourceSharingFilter](#pcsresourcesharingfilter)_ | Filter narrows the scope by restricting which children receive the<br />ResourceClaims. If absent, all children receive them (broadcast). |  |  |


#### PodClique



PodClique is a set of pods running the same image.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1beta1` | | |
| `kind` _string_ | `PodClique` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[PodCliqueSpec](#podcliquespec)_ | Spec defines the specification of a PodClique. |  |  |
| `status` _[PodCliqueStatus](#podcliquestatus)_ | Status defines the status of a PodClique. |  |  |


#### PodCliqueScalingGroup



PodCliqueScalingGroup is the schema to define scaling groups that is used to scale a group of PodClique's.
An instance of this custom resource will be created for every pod clique scaling group defined as part of PodCliqueSet.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1beta1` | | |
| `kind` _string_ | `PodCliqueScalingGroup` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[PodCliqueScalingGroupSpec](#podcliquescalinggroupspec)_ | Spec is the specification of the PodCliqueScalingGroup. |  |  |
| `status` _[PodCliqueScalingGroupStatus](#podcliquescalinggroupstatus)_ | Status is the status of the PodCliqueScalingGroup. |  |  |


#### PodCliqueScalingGroupConfig



PodCliqueScalingGroupConfig is a group of PodClique's that are scaled together.
Each member PodClique.Replicas will be computed as a product of PodCliqueScalingGroupConfig.Replicas and PodCliqueTemplateSpec.Spec.Replicas.
NOTE: If a PodCliqueScalingGroupConfig is defined, then for the member PodClique's, individual AutoScalingConfig cannot be defined.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `snapshot` _[SnapshotPolicy](#snapshotpolicy)_ | Snapshot enables capture and restore for this group's replicas. A member clique<br />participates when it has snapshot settings. |  |  |
| `name` _string_ | Name is the name of the PodCliqueScalingGroupConfig. This should be unique within the PodCliqueSet.<br />It allows consumers to give a semantic name to a group of PodCliques that needs to be scaled together. |  |  |
| `cliqueNames` _string array_ | CliqueNames is the ordered list of PodClique names that are part of the scaling group.<br />The order determines the group-wide pod indices exposed through the<br />grove.io/podcliquescalinggroup-pod-index Pod label and GROVE_PCSG_POD_INDEX environment variable. |  |  |
| `annotations` _object (keys:string, values:string)_ | Annotations is an unstructured key value map stored with a resource that may be<br />set by external tools to store and retrieve arbitrary metadata. They are not<br />queryable and should be preserved when modifying objects.<br />More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/annotations |  |  |
| `replicas` _integer_ | Replicas is the desired number of replicas for the scaling group at template level.<br />This allows one to control the replicas of the scaling group at startup.<br />If not specified, it defaults to 1. | 1 |  |
| `minAvailable` _integer_ | MinAvailable serves two purposes:<br />Gang Scheduling:<br />It defines the minimum number of replicas that are guaranteed to be gang scheduled.<br />Gang Termination:<br />It defines the minimum requirement of available replicas for a PodCliqueScalingGroup.<br />Violation of this threshold for a duration beyond TerminationDelay will result in termination of the PodCliqueSet replica that it belongs to.<br />Default: If not specified, it defaults to 1.<br />Constraints:<br />MinAvailable cannot be greater than Replicas.<br />If ScaleConfig is defined then its MinAvailable should not be less than ScaleConfig.MinReplicas. | 1 |  |
| `scaleConfig` _[AutoScalingConfig](#autoscalingconfig)_ | ScaleConfig is the horizontal pod autoscaler configuration for the pod clique scaling group. |  |  |
| `rollingUpdate` _[RollingUpdateConfiguration](#rollingupdateconfiguration)_ | RollingUpdate is the per-component update configuration for this PodCliqueScalingGroup.<br />It governs the rolling update of every constituent member PodClique. The member<br />PodCliqueTemplateSpecs must not carry their own RollingUpdate. |  |  |
| `resourceSharing` _[PCSGResourceSharingSpec](#pcsgresourcesharingspec) array_ | ResourceSharing defines shared ResourceClaims at the PCSG level.<br />Each entry references a template (internal or external) and specifies a Scope:<br />  - AllReplicas: one RC for the entire PCSG, shared across all replicas<br />  - PerReplica: one RC per PCSG replica, shared across all PCLQs in that replica<br />The optional Filter field controls which PodCliques receive the claims.<br />At PCSG level, only childCliqueNames filtering is available. |  |  |
| `topologyConstraint` _[TopologyConstraint](#topologyconstraint)_ | TopologyConstraint defines topology placement requirements for PodCliqueScalingGroup.<br />Must be equal to or stricter than parent PodCliqueSet constraints.<br />With the kueue scheduler backend, each PodClique of a replica is packed into a domain on its own, unless the<br />backend's enablePodSetGroupTopology option is enabled. Then the replica's PodCliques are packed into one domain<br />together, and a required constraint that Kueue cannot place as one group is rejected. See<br />KueueSchedulerConfiguration.EnablePodSetGroupTopology for the supported shapes. |  |  |


#### PodCliqueScalingGroupSpec



PodCliqueScalingGroupSpec is the specification of the PodCliqueScalingGroup.



_Appears in:_
- [PodCliqueScalingGroup](#podcliquescalinggroup)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicas` _integer_ | Replicas is the desired number of replicas for the PodCliqueScalingGroup.<br />If not specified, it defaults to 1. | 1 |  |
| `minAvailable` _integer_ | MinAvailable specifies the minimum number of ready replicas required for a PodCliqueScalingGroup to be considered operational.<br />A PodCliqueScalingGroup replica is considered "ready" when its associated PodCliques have sufficient ready or starting pods.<br />If MinAvailable is breached, it will be used to signal that the PodCliqueScalingGroup is no longer operating with the desired availability.<br />MinAvailable cannot be greater than Replicas. If ScaleConfig is defined then its MinAvailable should not be less than ScaleConfig.MinReplicas.<br />It serves two main purposes:<br />1. Gang Scheduling: MinAvailable defines the minimum number of replicas that are guaranteed to be gang scheduled.<br />2. Gang Termination: MinAvailable is used as a lower bound below which a PodGang becomes a candidate for Gang termination.<br />If not specified, it defaults to 1. | 1 |  |
| `cliqueNames` _string array_ | CliqueNames is the list of PodClique names that are configured in the<br />matching PodCliqueScalingGroup in PodCliqueSet.Spec.Template.PodCliqueScalingGroupConfigs. |  |  |


#### PodCliqueScalingGroupStatus



PodCliqueScalingGroupStatus is the status of the PodCliqueScalingGroup.



_Appears in:_
- [PodCliqueScalingGroup](#podcliquescalinggroup)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicas` _integer_ | Replicas is the observed number of replicas for the PodCliqueScalingGroup. |  |  |
| `scheduledReplicas` _integer_ | ScheduledReplicas is the number of replicas that are scheduled for the PodCliqueScalingGroup.<br />A replica of PodCliqueScalingGroup is considered "scheduled" when at least MinAvailable number<br />of pods in each constituent PodClique has been scheduled. | 0 |  |
| `availableReplicas` _integer_ | AvailableReplicas is the number of PodCliqueScalingGroup replicas that are available.<br />A PodCliqueScalingGroup replica is considered available when all constituent PodClique's have<br />PodClique.Status.ReadyReplicas greater than or equal to PodClique.Spec.MinAvailable | 0 |  |
| `updatedReplicas` _integer_ | UpdatedReplicas is the number of PodCliqueScalingGroup replicas that correspond with the latest PodCliqueSetGenerationHash. | 0 |  |
| `selector` _string_ | Selector is the selector used to identify the pods that belong to this scaling group. |  |  |
| `observedGeneration` _integer_ | ObservedGeneration is the most recent generation observed by the controller. |  |  |
| `lastErrors` _[LastError](#lasterror) array_ | LastErrors captures the last errors observed by the controller when reconciling the PodClique. |  |  |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#condition-v1-meta) array_ | Conditions represents the latest available observations of the PodCliqueScalingGroup by its controller. |  |  |
| `currentPodCliqueSetGenerationHash` _string_ | CurrentPodCliqueSetGenerationHash establishes a correlation to PodCliqueSet generation hash indicating<br />that the spec of the PodCliqueSet at this generation is fully realized in the PodCliqueScalingGroup. |  |  |
| `updateProgress` _[PodCliqueScalingGroupUpdateProgress](#podcliquescalinggroupupdateprogress)_ | UpdateProgress provides details about the ongoing update of the PodCliqueScalingGroup. |  |  |


#### PodCliqueScalingGroupUpdateProgress



PodCliqueScalingGroupUpdateProgress provides details about the ongoing update of the PodCliqueScalingGroup.



_Appears in:_
- [PodCliqueScalingGroupStatus](#podcliquescalinggroupstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `updateStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateStartedAt is the time at which the update started. |  |  |
| `updateEndedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateEndedAt is the time at which Grove does not have any work pending to manifest the update according to the<br />configured update strategy. For rolling update strategies where Grove handles the orchestration, while the update is<br />still in progress it will be nil, and will be set once the update finishes where all PodCliques are replaced by<br />Grove with the latest specification. For the OnDelete strategy, it is set to the same time as UpdateStartedAt, which<br />implies that there is no work pending on Grove. |  |  |
| `lastProgressedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | LastProgressedAt is the time at which the rolling update last made progress, meaning the number of<br />updated replicas increased. The ProgressDeadline is measured from it, and it is nil while no update is in<br />progress. |  |  |
| `podCliqueSetGenerationHash` _string_ | PodCliqueSetGenerationHash is the generation hash corresponding to the latest PodCliqueSet spec that this<br />PodCliqueScalingGroup should converge to. PodCliqueScalingGroupStatus.CurrentPodCliqueSetGenerationHash is set to<br />this hash once UpdateEndedAt is set, which marks the end of the update. |  |  |
| `updatedPodCliquesCount` _integer_ | UpdatedPodCliquesCount is the number of PodCliques that have been updated to the desired<br />PodCliqueSet generation hash. Recomputed each reconcile from child generation-hash labels. | 0 |  |
| `totalPodCliquesCount` _integer_ | TotalPodCliquesCount is the total number of PodCliques expected to exist for the PodCliqueScalingGroup<br />at the current spec. | 0 |  |


#### PodCliqueSet



PodCliqueSet is a set of PodGangs defining specification on how to spread and manage a gang of pods and monitoring their status.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1beta1` | | |
| `kind` _string_ | `PodCliqueSet` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[PodCliqueSetSpec](#podcliquesetspec)_ | Spec defines the specification of the PodCliqueSet. |  |  |
| `status` _[PodCliqueSetStatus](#podcliquesetstatus)_ | Status defines the status of the PodCliqueSet. |  |  |


#### PodCliqueSetReplicaReplacementProgress



PodCliqueSetReplicaReplacementProgress captures structural replacement progress for the source replica identified by
PodCliqueSetReplicaUpdateProgress.ReplicaIndex.



_Appears in:_
- [PodCliqueSetReplicaUpdateProgress](#podcliquesetreplicaupdateprogress)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `targetReplicaIndex` _integer_ | TargetReplicaIndex is the PodCliqueSet replica index created from the latest PodCliqueSet template. |  |  |
| `sourceCleanupCompletedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | SourceCleanupCompletedAt is the time when every applicable replica-scoped component confirmed<br />cleanup of the source replica identified by PodCliqueSetReplicaUpdateProgress.ReplicaIndex.<br />Grove persists this confirmation across reconciliations and operator restarts.<br />A same-index replacement requires this confirmation before creating target resources, so source<br />cleanup cannot delete newly created resources at the shared index. A different-index replacement<br />allows target creation while source cleanup is pending. Both replacement forms require confirmed<br />source cleanup before completion can be recorded.<br />This confirmation belongs to the source cleanup of this replacement attempt. Reusing the source<br />index as another replacement's target does not invalidate it. |  |  |
| `retiredSourceReplicaIndices` _integer array_ | RetiredSourceReplicaIndices lists source PodCliqueSet replica indices from earlier replacement<br />attempts whose resources still require cleanup. These indices remain reserved until cleanup completes.<br />The replacement cannot complete, or have its canceled progress removed, while this list is non-empty.<br />A nil or empty list means no retired-source cleanup remains pending. |  |  |
| `canceledAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | CanceledAt is the time when the replacement stopped contributing its target to the projected PodCliqueSet<br />identity set. |  |  |
| `cancellationMessage` _string_ | CancellationMessage explains why the replacement was canceled. |  |  |


#### PodCliqueSetReplicaUpdateProgress



PodCliqueSetReplicaUpdateProgress captures the progress of an update for a specific PodCliqueSet replica.



_Appears in:_
- [PodCliqueSetUpdateProgress](#podcliquesetupdateprogress)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicaIndex` _integer_ | ReplicaIndex is the replica being updated. During replica recreation, it is the source replica being replaced. |  |  |
| `replacement` _[PodCliqueSetReplicaReplacementProgress](#podcliquesetreplicareplacementprogress)_ | Replacement captures structural replacement progress for the source replica identified by ReplicaIndex.<br />It is populated only during PodCliqueSet replica recreation. |  |  |
| `updateStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateStartedAt is the time at which the update started for this PodCliqueSet replica index. |  |  |
| `updateEndedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateEndedAt is the time at which the update ended for this PodCliqueSet replica index.<br />The update ends when all child resources have been updated with the latest specification, when all Pods are<br />running the latest specification. |  |  |
| `inFlightEpochs` _string array_ | InFlightEpochs are the grove.io/epochs of the PodGangs currently being rolled (in flight) for this replica's<br />coherent update. The orchestrator waits for the PodGangs at these epochs to become ready before advancing to the<br />next iteration. Today a single epoch is in flight at a time; the field is a list so that a future iteration<br />supporting concurrent in-flight batches needs no API change.<br />It is cleared once the coherent update for this replica completes. |  |  |
| `message` _string_ | Message describes the current reason the orchestrator has not advanced the coherent update this reconcile. Populated<br />whenever any advance precondition is not met: PodGangs at the current InFlightEpochs not yet reporting LastReady,<br />subsumed pods still coming up, or an availability budget preventing further takedown.<br />Cleared once all preconditions hold. |  |  |


#### PodCliqueSetScalingProgress



PodCliqueSetScalingProgress records replica-index selections while their managed child resources converge to the desired scaling state.



_Appears in:_
- [PodCliqueSetStatus](#podcliquesetstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `scaleOutReplicaIndices` _integer array_ | ScaleOutReplicaIndices are replica indices selected for provisioning.<br />An index is added when allocated for scale-out and removed after all expected standalone PodCliques and<br />PodCliqueScalingGroups for it exist. Recording the index reserves it while provisioning is incomplete. |  |  |
| `scaleInReplicaIndices` _integer array_ | ScaleInReplicaIndices are replica indices selected for removal.<br />Availability-aware selection may add indices in any order rather than removing only the highest indices.<br />An index is removed after no managed child resources remain for it, preventing premature reuse during deletion. |  |  |


#### PodCliqueSetSpec



PodCliqueSetSpec defines the specification of a PodCliqueSet.



_Appears in:_
- [PodCliqueSet](#podcliqueset)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicas` _integer_ | Replicas is the number of desired replicas of the PodCliqueSet. | 0 |  |
| `updateStrategy` _[PodCliqueSetUpdateStrategy](#podcliquesetupdatestrategy)_ | UpdateStrategy defines the strategy for updating replicas when<br />templates change. This applies to both standalone PodCliques and<br />PodCliqueScalingGroups. |  |  |
| `revisionHistoryLimit` _integer_ | RevisionHistoryLimit is the maximum number of old ControllerRevisions to retain.<br />The revision matching spec.template does not count toward this limit and is not pruned.<br />Pruning pauses until all replicas are updated and available.<br />Defaults to 10. | 10 | Minimum: 0 <br /> |
| `template` _[PodCliqueSetTemplateSpec](#podcliquesettemplatespec)_ | Template describes the template spec for PodGangs that will be created in the PodCliqueSet. |  |  |


#### PodCliqueSetStatus



PodCliqueSetStatus defines the status of a PodCliqueSet.



_Appears in:_
- [PodCliqueSet](#podcliqueset)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `observedGeneration` _integer_ | ObservedGeneration is the most recent generation observed by the controller. |  |  |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#condition-v1-meta) array_ | Conditions represents the latest available observations of the PodCliqueSet by its controller. |  |  |
| `lastErrors` _[LastError](#lasterror) array_ | LastErrors captures the last errors observed by the controller when reconciling the PodCliqueSet. |  |  |
| `replicas` _integer_ | Replicas is the total number of PodCliqueSet replicas created. |  |  |
| `updatedReplicas` _integer_ | UpdatedReplicas is the number of replicas that have been updated to the desired revision of the PodCliqueSet. | 0 |  |
| `availableReplicas` _integer_ | AvailableReplicas is the number of PodCliqueSet replicas that are available.<br />A PodCliqueSet replica is considered available when all standalone PodCliques within that replica<br />have MinAvailableBreached condition = False AND all PodCliqueScalingGroups (PCSG) within that replica<br />have MinAvailableBreached condition = False. | 0 |  |
| `hpaPodSelector` _string_ | Selector is the label selector that determines which pods are part of the PodGang.<br />PodGang is a unit of scale and this selector is used by HPA to scale the PodGang based on metrics captured for<br />the pods that match this selector. |  |  |
| `currentGenerationHash` _string_ | CurrentGenerationHash is a hash value generated out of a collection of fields in a PodCliqueSet.<br />Since only a subset of fields is taken into account when generating the hash, not every change in the PodCliqueSetSpec will<br />be accounted for when generating this hash value. A field in PodCliqueSetSpec is included if a change to it triggers<br />a rolling recreate of PodCliques and/or PodCliqueScalingGroups.<br />Only if this value is not nil and the newly computed hash value is different from the persisted CurrentGenerationHash value<br />then an update needs to be triggered. |  |  |
| `appliedSchedulingConfigurationHash` _string_ | AppliedSchedulingConfigurationHash identifies the scheduling configuration<br />fully realized by all expected PodCliqueSet replicas. The scheduling<br />configuration currently comprises the effective MinAvailable values of all<br />PodClique templates and PodCliqueScalingGroup configs.<br />A nil value identifies an object created before scheduling-configuration<br />hashing was introduced. |  |  |
| `updateProgress` _[PodCliqueSetUpdateProgress](#podcliquesetupdateprogress)_ | UpdateProgress represents the progress of an update. |  |  |
| `scalingProgress` _[PodCliqueSetScalingProgress](#podcliquesetscalingprogress)_ | ScalingProgress records replica indices selected for scale-out or scale-in.<br />Availability-aware scale-in can remove replicas out of index order, so active replica indices may no longer<br />form the contiguous range [0, spec.replicas). Persisting selections ensures all components reconcile the same<br />sparse set of replica identities while scaling is in progress. It is nil when no scaling operation is in progress. |  |  |


#### PodCliqueSetTemplateSpec



PodCliqueSetTemplateSpec defines a template spec for a PodGang.
A PodGang does not have a RestartPolicy field because the restart policy is predefined:
If the number of pods in any of the cliques falls below the threshold, the entire PodGang will be restarted.
The threshold is determined by either:
- The value of "MinReplicas", if specified in the ScaleConfig of that clique, or
- The "Replicas" value of that clique



_Appears in:_
- [PodCliqueSetSpec](#podcliquesetspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cliques` _[PodCliqueTemplateSpec](#podcliquetemplatespec) array_ | Cliques is a slice of cliques that make up the PodGang. There should be at least one PodClique. |  | MinItems: 1 <br /> |
| `cliqueStartupType` _[CliqueStartupType](#cliquestartuptype)_ | StartupType defines the type of startup dependency amongst the cliques within a PodGang.<br />If it is not defined then default of CliqueStartupTypeAnyOrder is used. | CliqueStartupTypeAnyOrder | Enum: [CliqueStartupTypeAnyOrder CliqueStartupTypeInOrder CliqueStartupTypeExplicit] <br /> |
| `priorityClassName` _string_ | PriorityClassName is the name of the PriorityClass to be used for the PodCliqueSet.<br />If specified, indicates the priority of the PodCliqueSet. "system-node-critical" and<br />"system-cluster-critical" are two special keywords which indicate the<br />highest priorities with the former being the highest priority. Any other<br />name must be defined by creating a PriorityClass object with that name.<br />If not specified, the pod priority will be default or zero if there is no default. |  |  |
| `headlessServiceConfig` _[HeadlessServiceConfig](#headlessserviceconfig)_ | HeadlessServiceConfig defines the config options for the headless service.<br />If present, create headless service for each PodGang. |  |  |
| `topologyConstraint` _[TopologyConstraint](#topologyconstraint)_ | TopologyConstraint defines topology placement requirements for PodCliqueSet. |  |  |
| `terminationDelay` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | TerminationDelay is the delay after which the gang termination will be triggered.<br />A gang is a candidate for termination if number of running pods fall below a threshold for any PodClique.<br />If a PodGang remains a candidate past TerminationDelay then it will be terminated. This allows additional time<br />to the backend scheduler to re-schedule sufficient pods in the PodGang that will result in having the total number of<br />running pods go above the threshold.<br />Defaults to 4 hours. |  |  |
| `resourceClaimTemplates` _[ResourceClaimTemplateConfig](#resourceclaimtemplateconfig) array_ | ResourceClaimTemplates declares named ResourceClaimTemplateSpecs that can be<br />referenced by name from resourceSharing fields at any level in the hierarchy. |  |  |
| `resourceSharing` _[PCSResourceSharingSpec](#pcsresourcesharingspec) array_ | ResourceSharing defines shared ResourceClaims at the PCS level.<br />Each entry references a template (internal or external) and specifies a Scope:<br />  - AllReplicas: one RC for the entire PCS, shared across ALL pods in ALL replicas<br />  - PerReplica: one RC per PCS replica, shared across ALL pods in that replica<br />The optional Filter field controls which children receive the claims. |  |  |
| `podCliqueScalingGroups` _[PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig) array_ | PodCliqueScalingGroupConfigs is a list of scaling groups for the PodCliqueSet. |  |  |


#### PodCliqueSetUpdateProgress



PodCliqueSetUpdateProgress captures the progress of an update of the PodCliqueSet.



_Appears in:_
- [PodCliqueSetStatus](#podcliquesetstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `requiresReplicaRecreation` _boolean_ | RequiresReplicaRecreation indicates that this update must replace PodCliqueSet replicas instead of only executing<br />spec.updateStrategy. Grove sets this field when scheduling configuration changes and preserves it across superseding<br />updates until replica recreation completes. |  |  |
| `targetSchedulingConfigurationHash` _string_ | TargetSchedulingConfigurationHash identifies the scheduling configuration that this update must converge to.<br />On successful completion, it is copied to PodCliqueSetStatus.AppliedSchedulingConfigurationHash.<br />Older operators may omit this field during upgrades and downgrades. |  |  |
| `previousGenerationHash` _string_ | PreviousGenerationHash identifies the PodCliqueSet generation that was the update target immediately<br />before the current update was initialized. It distinguishes replicas that had converged to the previous target from<br />replicas that had not. |  |  |
| `updateStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateStartedAt is the time at which the update started for the PodCliqueSet. |  |  |
| `updateEndedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateEndedAt is the time at which Grove does not have any work pending to manifest the update.<br />For ordinary template-only updates, completion follows the configured update strategy:<br /> - For rolling update strategies where Grove handles the orchestration, it remains nil while the update<br />   is in progress and is set once Grove has updated all required child resources with the latest specification.<br /> - For the OnDelete strategy, it is set to the same time as UpdateStartedAt because Grove does not<br />   orchestrate replacement of existing Pods for an ordinary template-only update.<br />A scheduling-configuration change requires structural replica recreation regardless of the configured<br />strategy, including OnDelete. For such an update, this field remains nil until all required replacements<br />complete and Grove advances AppliedSchedulingConfigurationHash to TargetSchedulingConfigurationHash. |  |  |
| `updatedPodCliquesCount` _integer_ | UpdatedPodCliquesCount is the number of PodCliques that have been updated to the desired PodCliqueSet<br />generation hash. Recomputed each reconcile from child generation-hash labels. | 0 |  |
| `totalPodCliquesCount` _integer_ | TotalPodCliquesCount is the total number of PodCliques expected to exist for the PodCliqueSet at the<br />current spec. | 0 |  |
| `updatedPodCliqueScalingGroupsCount` _integer_ | UpdatedPodCliqueScalingGroupsCount is the number of PodCliqueScalingGroups that have been updated to the<br />desired PodCliqueSet generation hash. | 0 |  |
| `totalPodCliqueScalingGroupsCount` _integer_ | TotalPodCliqueScalingGroupsCount is the total number of PodCliqueScalingGroups expected to exist for the<br />PodCliqueSet at the current spec. | 0 |  |
| `currentlyUpdating` _[PodCliqueSetReplicaUpdateProgress](#podcliquesetreplicaupdateprogress) array_ | CurrentlyUpdating captures the progress of the PodCliqueSet replicas that are currently being updated.<br />For ordinary template-only updates, this field is populated only for rolling update strategies where<br />Grove handles the orchestration. It is not set for ordinary template-only updates under OnDelete.<br />Structural replica recreation populates this field regardless of the configured strategy, including OnDelete. |  |  |
| `inScopeStandalonePodCliques` _string array_ | InScopeStandalonePodCliques captures the names of standalone PodCliques whose pod template<br />changed and are therefore in scope for the current coherent update. It names what changed,<br />not what has finished updating. The set is preserved for the lifetime of the update and is<br />cleared when UpdateEndedAt is set. If another update lands while this coherent update is still<br />in progress, and it changes a different set of components, those component names are merged into<br />this set rather than replacing it, so no in-flight component's update is dropped. Only populated<br />for the Coherent strategy. |  |  |
| `inScopePodCliqueScalingGroups` _string array_ | InScopePodCliqueScalingGroups captures the config names of PodCliqueScalingGroups that had at<br />least one constituent PodClique whose pod template changed and are therefore in scope for the<br />current coherent update. It names what changed, not what has finished updating. The set is<br />preserved for the lifetime of the update and is cleared when UpdateEndedAt is set. If another<br />update lands while this coherent update is still in progress, and it changes a different set of<br />components, those config names are merged into this set rather than replacing it, so no<br />in-flight component's update is dropped. Only populated for the Coherent strategy. |  |  |


#### PodCliqueSetUpdateStrategy



PodCliqueSetUpdateStrategy defines the update strategy for a PodCliqueSet.



_Appears in:_
- [PodCliqueSetSpec](#podcliquesetspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `type` _[UpdateStrategyType](#updatestrategytype)_ | Type indicates the type of update strategy.<br />This strategy applies uniformly to both standalone PodCliques and<br />PodCliqueScalingGroups within the PodCliqueSet.<br />Default is RollingRecreate. | RollingRecreate | Enum: [Coherent RollingRecreate OnDelete] <br /> |


#### PodCliqueSnapshot



PodCliqueSnapshot selects the containers to capture in each Pod of a clique.



_Appears in:_
- [PodCliqueSpec](#podcliquespec)
- [PodCliqueSpec](#podcliquespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `startupPolicy` _[SnapshotStartupPolicy](#snapshotstartuppolicy)_ | StartupPolicy controls startup while a snapshot is pending. Defaults to Immediate. |  | Enum: [Immediate WaitForCheckpoint] <br /> |
| `snapshotRef` _string_ | SnapshotRef names an existing snapshot in the same namespace as the PodCliqueSet.<br />It names a PodGroupSnapshot for a scaling group or a PodSnapshot for a standalone PodClique.<br />If omitted, Grove manages capture automatically. |  | MaxLength: 253 <br />MinLength: 1 <br /> |
| `captureDeadlineSeconds` _integer_ | CaptureDeadlineSeconds bounds an automatic capture. If omitted, Grove chooses the deadline. |  | Minimum: 1 <br /> |
| `containers` _[SnapshotContainer](#snapshotcontainer) array_ | Containers selects the regular containers to capture. Exactly one target is supported. |  | MaxItems: 1 <br />MinItems: 1 <br /> |
| `additionalContainers` _string array_ | AdditionalContainers lists regular containers that run during capture without being captured. |  | items:MaxLength: 63 <br />items:Pattern: ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ <br /> |
| `memberIDs` _string array_ | MemberIDs maps this clique's Pod indices to the member IDs of an existing group snapshot.<br />It is valid only when the owning scaling group names a snapshot. The list has one entry<br />per Pod in the clique. Omission uses Grove's group-wide Pod indices. |  | MaxItems: 256 <br />MinItems: 1 <br />items:MaxLength: 63 <br />items:Pattern: ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ <br /> |


#### PodCliqueSpec



PodCliqueSpec defines the specification of a PodClique.



_Appears in:_
- [PodClique](#podclique)
- [PodCliqueTemplateSpec](#podcliquetemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `snapshot` _[PodCliqueSnapshot](#podcliquesnapshot)_ | Snapshot selects the containers to capture in each Pod. For a scaling group member,<br />it participates in the group's snapshot. For a standalone clique, it enables snapshotting. |  |  |
| `roleName` _string_ | RoleName is the name of the role that this PodClique will assume. |  |  |
| `podSpec` _[PodSpec](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#podspec-v1-core)_ | Spec is the spec of the pods in the clique. |  |  |
| `replicas` _integer_ | Replicas is the number of replicas of the pods in the clique. It cannot be less than 1.<br />In a PodCliqueSet clique template, a change applies only to PodCliques created from now on;<br />existing ones must be scaled directly with kubectl scale pclq. |  |  |
| `minAvailable` _integer_ | MinAvailable serves two purposes:<br />1. It defines the minimum number of pods that are guaranteed to be gang scheduled.<br />2. It defines the minimum requirement of available pods in a PodClique. Violation of this threshold will result<br />in termination of the PodGang that it belongs to.<br />If MinAvailable is not set, then it defaults to 1. | 1 |  |
| `startsAfter` _string array_ | StartsAfter provides you a way to explicitly define the startup dependencies amongst cliques.<br />If CliqueStartupType in PodGang has been set to 'CliqueStartupTypeExplicit', then to create an ordered start<br />amongst PodClique's StartsAfter can be used. A forest of DAG's can be defined to model any start order dependencies.<br />If there are more than one PodClique's defined and StartsAfter is not set for any of them, then their startup order<br />is random at best and must not be relied upon.<br />Validations:<br />1. If a StartsAfter has been defined and one or more cycles are detected in DAG's then it will be flagged as validation error.<br />2. If StartsAfter is defined and does not identify any PodClique then it will be flagged as a validation error. |  |  |
| `autoScalingConfig` _[AutoScalingConfig](#autoscalingconfig)_ | ScaleConfig is the horizontal pod autoscaler configuration for a PodClique. |  |  |


#### PodCliqueStatus



PodCliqueStatus defines the status of a PodClique.



_Appears in:_
- [PodClique](#podclique)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `observedGeneration` _integer_ | ObservedGeneration is the most recent generation observed by the controller. |  |  |
| `lastErrors` _[LastError](#lasterror) array_ | LastErrors captures the last errors observed by the controller when reconciling the PodClique. |  |  |
| `replicas` _integer_ | Replicas is the total number of non-terminated Pods targeted by this PodClique. |  |  |
| `readyReplicas` _integer_ | ReadyReplicas is the number of ready Pods targeted by this PodClique. | 0 |  |
| `updatedReplicas` _integer_ | UpdatedReplicas is the number of Pods that have been updated and are at the desired revision of the PodClique. | 0 |  |
| `scheduleGatedReplicas` _integer_ | ScheduleGatedReplicas is the number of Pods that have been created with one or more scheduling gate(s) set.<br />Sum of ReadyReplicas and ScheduleGatedReplicas will always be <= Replicas. | 0 |  |
| `scheduledReplicas` _integer_ | ScheduledReplicas is the number of Pods that have been scheduled by the backend scheduler. | 0 |  |
| `lastScheduled` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | LastScheduled is the time at which the PodCliqueScheduled condition most recently became True.<br />It is nil until the PodClique is first scheduled and is never reset to nil once set. If the<br />PodClique later drops below its scheduled count and is then scheduled again, this advances to<br />the time of that later transition. |  |  |
| `hpaPodSelector` _string_ | Selector is the label selector that determines which pods are part of the PodClique.<br />PodClique is a unit of scale and this selector is used by HPA to scale the PodClique based on metrics captured<br />for the pods that match this selector. |  |  |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#condition-v1-meta) array_ | Conditions represents the latest available observations of the clique by its controller. |  |  |
| `currentPodCliqueSetGenerationHash` _string_ | CurrentPodCliqueSetGenerationHash establishes a correlation to PodCliqueSet generation hash indicating<br />that the spec of the PodCliqueSet at this generation is fully realized in the PodClique. |  |  |
| `currentPodTemplateHash` _string_ | CurrentPodTemplateHash establishes a correlation to PodClique template hash indicating<br />that the spec of the PodClique at this template hash is fully realized in the PodClique. |  |  |
| `updateProgress` _[PodCliqueUpdateProgress](#podcliqueupdateprogress)_ | UpdateProgress provides details about the ongoing update of the PodClique. |  |  |


#### PodCliqueTemplateSpec



PodCliqueTemplateSpec defines a template spec for a PodClique.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name must be unique within a PodCliqueSet and is used to denote a role.<br />Once set it cannot be updated.<br />More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/names#names |  |  |
| `labels` _object (keys:string, values:string)_ | Labels is a map of string keys and values that can be used to organize and categorize<br />(scope and select) objects. May match selectors of replication controllers<br />and services.<br />More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/labels |  |  |
| `annotations` _object (keys:string, values:string)_ | Annotations is an unstructured key value map stored with a resource that may be<br />set by external tools to store and retrieve arbitrary metadata. They are not<br />queryable and should be preserved when modifying objects.<br />More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/annotations |  |  |
| `topologyConstraint` _[TopologyConstraint](#topologyconstraint)_ | TopologyConstraint defines topology placement requirements for PodClique.<br />Must be equal to or stricter than parent resource constraints. |  |  |
| `resourceSharing` _[ResourceSharingSpec](#resourcesharingspec) array_ | ResourceSharing defines shared ResourceClaims for this PodClique.<br />Each entry references a template (internal or external) and specifies a Scope:<br />  - AllReplicas: one RC per PCLQ, shared by all replica pods<br />  - PerReplica: one RC per PCLQ replica, shared by all pods within that replica<br />This is distinct from adding ResourceClaimTemplate inside<br />Spec.PodSpec.ResourceClaims[x].ResourceClaimTemplateName, which creates a unique<br />ResourceClaim for each pod.<br />PCLQs have no children to filter, so no Filter field is available. |  |  |
| `rollingUpdate` _[RollingUpdateConfiguration](#rollingupdateconfiguration)_ | RollingUpdate is the per-component update configuration for this PodClique. It applies only to<br />a standalone PodClique. Setting it on a PodCliqueTemplateSpec whose Name appears in any<br />PodCliqueScalingGroupConfig.CliqueNames (a PCSG-owned PodClique) is not allowed and is rejected<br />by the PodCliqueSet validating webhook. A PCSG-owned PodClique is instead governed by the<br />owning PodCliqueScalingGroup's RollingUpdate. |  |  |
| `spec` _[PodCliqueSpec](#podcliquespec)_ | Specification of the desired behavior of a PodClique.<br />More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#spec-and-status |  |  |


#### PodCliqueUpdateProgress



PodCliqueUpdateProgress provides details about the ongoing update of the PodClique.



_Appears in:_
- [PodCliqueStatus](#podcliquestatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `updateStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateStartedAt is the time at which the update started. |  |  |
| `updateEndedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | UpdateEndedAt is the time at which Grove does not have any work pending to manifest the update according to the<br />configured update strategy. For rolling update strategies where Grove handles the orchestration, while the update is<br />still in progress it will be nil, and will be set once the update finishes where all Pods are replaced by Grove with<br />the latest specification. For the OnDelete strategy, it is set to the same time as UpdateStartedAt, which implies<br />that there is no work pending on Grove. As can be observed with the OnDelete strategy, UpdateEndedAt being set does<br />not necessarily mean that all Pods are running with the latest specifications. |  |  |
| `lastProgressedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#time-v1-meta)_ | LastProgressedAt is the time at which the rolling update last made progress, meaning the number of<br />updated replicas increased. The ProgressDeadline is measured from it, and it is nil while no update is in<br />progress. |  |  |
| `podCliqueSetGenerationHash` _string_ | PodCliqueSetGenerationHash is the generation hash corresponding to the latest PodCliqueSet spec that this<br />PodClique should converge to. PodCliqueStatus.CurrentPodCliqueSetGenerationHash is set to this hash once<br />UpdateEndedAt is set, which marks the end of the update. |  |  |
| `podTemplateHash` _string_ | PodTemplateHash is the template hash of the PodClique that the Pods of this PodClique should converge to.<br />This hash is used to segregate Pods which are up to date with the specification, and ones which are outdated for<br />preferential deletions in rolling update strategies, and in all strategies for scale-ins.<br />PodCliqueStatus.CurrentPodTemplateHash is set to this hash once UpdateEndedAt is set, which marks the end of the update. |  |  |
| `updatedScheduledReplicas` _integer_ | UpdatedScheduledReplicas is the number of Pods at PodTemplateHash (the target hash of this update) that<br />have been scheduled. It is maintained only while the update is in progress. The coherent update engine<br />reads it to confirm that Pods subsumed in the current sub-step are placed before the next sub-step takes<br />more Pods down, since MaxUnavailable rather than readiness bounds availability. Once UpdateEndedAt is<br />set it carries no further meaning. |  |  |


#### PodGangEntry



PodGangEntry describes one scheduling batch, identified by its epoch, that materializes into one
or more PodGangs. An Anchor entry materializes into a single anchor PodGang; a Tail or ScaleOut
entry materializes into one PodGang per (PodCliqueScalingGroup, replica index) it carries.



_Appears in:_
- [PodGangMapSpec](#podgangmapspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `epoch` _string_ | Epoch is the identity of this entry and the group of PodGangs materialized from it. It serves<br />two purposes.<br />  - Identity: it is unique across entries within a PodGangMap and is the listMapKey. Every<br />    PodGang materialized from this entry carries it as the grove.io/epoch label, so those<br />    PodGangs are grouped by it.<br />  - Ordering: DependsOn references epochs, and comparing epochs orders entries so scheduling<br />    dependencies can be expressed and the most recent anchor found.<br />The value is a monotonic unix-nano integer used only as a distinct, orderable key. It is not<br />interpreted as a wall-clock time. |  |  |
| `podCliqueSetGenerationHash` _string_ | PodCliqueSetGenerationHash is the PodCliqueSet generation hash that pods in this PodGang<br />must match. Used by PodClique and PodCliqueScalingGroup reconcilers to create pods at the<br />correct spec version and to distinguish old pods from new pods during a coherent update. |  |  |
| `role` _[PodGangEntryRole](#podgangentryrole)_ | Role classifies this entry as anchor, tail or scale-out.<br />See PodGangEntryRole for the meaning of each value. |  | Enum: [Anchor Tail ScaleOut] <br /> |
| `podCliques` _object (keys:string, values:integer)_ | PodCliques maps standalone PodClique name to the number of pods that belong to this PodGang.<br />Only standalone PodCliques (not owned by a PodCliqueScalingGroup) are listed here.<br />PodCliques owned by a PodCliqueScalingGroup derive their PodGang association via<br />PCSGReplicaIndices below. |  |  |
| `pcsgReplicaIndices` _object (keys:string, values:integer array)_ | PCSGReplicaIndices maps a PodCliqueScalingGroup config name to the PCSG replica indices this<br />entry carries. For a non-anchor entry the PodGang materializer expands these into one PodGang<br />per index. Indices are stable identities that survive entry reshuffles, so a PodClique<br />reconciler for a PodCliqueScalingGroup-owned PodClique can find its target PodGang by looking<br />up its replica index here. |  |  |
| `dependsOn` _string array_ | DependsOn lists the epochs whose PodGangs must be scheduled before this entry's PodGang<br />becomes eligible for scheduling. An empty DependsOn means the entry has no scheduling<br />dependency and its PodGang is eligible for scheduling immediately. |  |  |


#### PodGangEntryRole

_Underlying type:_ _string_

PodGangEntryRole classifies the role a PodGangMap entry plays in a PodCliqueSet replica.

_Validation:_
- Enum: [Anchor Tail ScaleOut]

_Appears in:_
- [PodGangEntry](#podgangentry)

| Field | Description |
| --- | --- |
| `Anchor` | PodGangEntryRoleAnchor marks the entry that carries the MinAvailable replicas.<br />It holds every standalone PodClique and each PodCliqueScalingGroup's MinAvailable replicas.<br />It materializes into a single PodGang.<br /> |
| `Tail` | PodGangEntryRoleTail marks a non-anchor entry that holds a PodCliqueScalingGroup's replica<br />indices above MinAvailable, as declared by the template. It materializes into one PodGang per<br />replica index.<br /> |
| `ScaleOut` | PodGangEntryRoleScaleOut marks the entry that holds PodCliqueScalingGroup replicas added by a<br />steady-state scale-out beyond the template. It materializes into one PodGang per replica index.<br />The entry is created for every PodCliqueSet that has a PodCliqueScalingGroup, starting empty, and<br />is kept while its DependsOn anchor is non-empty and carries the same generation hash. An empty<br />ScaleOut advances with its anchor without changing its epoch or dependency. It offers a stable<br />scale-out epoch that downstream reconcilers use when independently constructing PodGang names.<br /> |


#### PodGangMap



PodGangMap is the desired-state mapping between PodGangs and their constituent
PodClique and PodCliqueScalingGroup pod counts for a single PodCliqueSet replica.
One PodGangMap resource exists per PodCliqueSet replica, named <pcs-name>-<pcs-replica-index>.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `grove.io/v1beta1` | | |
| `kind` _string_ | `PodGangMap` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[PodGangMapSpec](#podgangmapspec)_ | Spec defines the desired PodGang-to-pod-count mapping for a PodCliqueSet replica. |  |  |


#### PodGangMapSpec



PodGangMapSpec defines the desired PodGang composition for a PodCliqueSet replica.



_Appears in:_
- [PodGangMap](#podgangmap)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `podCliqueSetReplicaIndex` _integer_ | PodCliqueSetReplicaIndex is the index of the PodCliqueSet replica this map belongs to. |  |  |
| `entries` _[PodGangEntry](#podgangentry) array_ | Entries is the ordered list of desired PodGang entries for this PodCliqueSet replica. An Anchor<br />entry materializes into one PodGang. A Tail or ScaleOut entry materializes into one PodGang per<br />PodCliqueScalingGroup replica index it carries. |  |  |


#### ResourceClaimTemplateConfig



ResourceClaimTemplateConfig defines a named ResourceClaimTemplateSpec that can be
referenced by ResourceSharingSpec entries in resourceSharing fields.



_Appears in:_
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name is a unique identifier for this template within the PodCliqueSet. |  |  |
| `templateSpec` _[ResourceClaimTemplateSpec](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#resourceclaimtemplatespec-v1-resource)_ | TemplateSpec is the ResourceClaimTemplate spec used to create ResourceClaim objects. |  |  |


#### ResourceSharingScope

_Underlying type:_ _string_

ResourceSharingScope defines the sharing scope for resource claims.

_Validation:_
- Enum: [AllReplicas PerReplica]

_Appears in:_
- [PCSGResourceSharingSpec](#pcsgresourcesharingspec)
- [PCSResourceSharingSpec](#pcsresourcesharingspec)
- [ResourceSharingSpec](#resourcesharingspec)

| Field | Description |
| --- | --- |
| `AllReplicas` | ResourceSharingScopeAllReplicas creates one ResourceClaim per instance of the owning<br />resource (PCS, PCLQ, or PCSG), shared across all replicas and pods within that instance.<br /> |
| `PerReplica` | ResourceSharingScopePerReplica creates one ResourceClaim per replica, shared<br />across all pods within that replica.<br /> |


#### ResourceSharingSpec



ResourceSharingSpec contains the common fields shared by all levels of
resource sharing (PCS, PCSG, PCLQ). It is used directly for PCLQ-level
resource sharing where no filter is needed.



_Appears in:_
- [PCSGResourceSharingSpec](#pcsgresourcesharingspec)
- [PCSResourceSharingSpec](#pcsresourcesharingspec)
- [PodCliqueTemplateSpec](#podcliquetemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the referenced template. Resolved by first looking up<br />PodCliqueSetTemplateSpec.ResourceClaimTemplates; if no match is found,<br />the operator looks for a Kubernetes ResourceClaimTemplate object in the<br />target namespace. Internal templates shadow external ones with the same name. |  |  |
| `namespace` _string_ | Namespace of the external ResourceClaimTemplate. When set, the name is<br />resolved as an external Kubernetes ResourceClaimTemplate in the given<br />namespace. When empty, defaults to the PCS namespace during resolution. |  |  |
| `scope` _[ResourceSharingScope](#resourcesharingscope)_ | Scope determines the sharing granularity for the ResourceClaims created from<br />this template. |  | Enum: [AllReplicas PerReplica] <br /> |


#### RollingUpdateConfiguration



RollingUpdateConfiguration carries per-component knobs for a rolling update. It attaches to each
standalone PodCliqueTemplateSpec and to each PodCliqueScalingGroupConfig, keeping the
configuration next to the component it governs. These knobs are per-component because components
differ in how much disruption they tolerate and how long they take to make progress, so a single
PodCliqueSet-wide value cannot express them. The configuration is strategy-agnostic. It governs
the RollingRecreate strategy today and is reused by the Coherent strategy. It does not apply to
the OnDelete strategy, where the PodCliqueSet validating webhook rejects it if set. Defaulting
never clears it, so removing it when switching to OnDelete is left to the consumer.



_Appears in:_
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)
- [PodCliqueTemplateSpec](#podcliquetemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `maxUnavailable` _integer_ | MaxUnavailable is the maximum number of replicas of a resource that may be unavailable<br />at any moment during an update, measured against the desired replica count.<br />When omitted, this field remains unset in the resource. The operator resolves its<br />effective value at runtime:<br />  - RollingRecreate: 1.<br />  - Coherent: the component's minAvailable.<br />A stored value takes precedence, including defaults persisted by older webhooks.<br />Grove cannot distinguish those defaults from user-configured values. Remove the<br />stored value to use the runtime default.<br />Validation:<br />  - When set, must be greater than 0.<br />  - Coherent: must not be less than the component's minAvailable.<br />  - OnDelete: RollingUpdate must not be set. The PodCliqueSet validating webhook rejects a<br />    RollingUpdateConfiguration on any component when the strategy is OnDelete. |  |  |
| `progressDeadline` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | ProgressDeadline tracks the progress of this component's rolling update. If the component,<br />a PodClique or a PodCliqueScalingGroup, shows no observable progress within this duration, the<br />breach is reported through the UpdateInProgress condition, whose Status is set to Unknown with<br />reason ProgressDeadlineExceeded. If nil, this component does not report progress-deadline<br />breaches and its update can wait indefinitely for progress. |  |  |


#### SchedulerTopologyBinding



SchedulerTopologyBinding identifies the topology resource through which a
scheduler backend is bound to this ClusterTopologyBinding.



_Appears in:_
- [ClusterTopologyBindingSpec](#clustertopologybindingspec)
- [SchedulerTopologyStatus](#schedulertopologystatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `schedulerName` _string_ | SchedulerName is the name of the scheduler backend (e.g., "kai-scheduler"). |  | Required: \{\} <br /> |
| `topologyReference` _string_ | TopologyReference is the name of the backend-specific topology resource<br />bound to this ClusterTopologyBinding. |  | Required: \{\} <br /> |


#### SchedulerTopologyStatus



SchedulerTopologyStatus reports whether a scheduler backend's bound topology
resource matches this ClusterTopologyBinding.



_Appears in:_
- [ClusterTopologyBindingStatus](#clustertopologybindingstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `schedulerName` _string_ | SchedulerName is the name of the scheduler backend (e.g., "kai-scheduler"). |  | Required: \{\} <br /> |
| `topologyReference` _string_ | TopologyReference is the name of the backend-specific topology resource<br />bound to this ClusterTopologyBinding. |  | Required: \{\} <br /> |
| `inSync` _boolean_ | InSync is true when the scheduler backend topology levels match the ClusterTopologyBinding levels. |  |  |
| `schedulerBackendTopologyObservedGeneration` _integer_ | SchedulerBackendTopologyObservedGeneration is the generation of the backend topology<br />resource that was last compared. Zero if the resource was not found. |  |  |
| `message` _string_ | Message provides detail when InSync is false. |  |  |


#### SnapshotContainer



SnapshotContainer configures one capture target.



_Appears in:_
- [PodCliqueSnapshot](#podcliquesnapshot)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name identifies a regular container in the Pod template. |  | MaxLength: 63 <br />Pattern: `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$` <br /> |
| `settings` _[RawExtension](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#rawextension-runtime-pkg)_ | Settings contains Snapshot's per-container settings, such as checkpointReadinessProbe and<br />lifecycle. Grove takes the container name from Name. Settings must omit name.<br />Snapshot validates the remaining fields. |  | Type: object <br /> |


#### SnapshotPolicy



SnapshotPolicy configures capture and restore for a scaling group or a standalone PodClique.



_Appears in:_
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)
- [PodCliqueSnapshot](#podcliquesnapshot)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `startupPolicy` _[SnapshotStartupPolicy](#snapshotstartuppolicy)_ | StartupPolicy controls startup while a snapshot is pending. Defaults to Immediate. |  | Enum: [Immediate WaitForCheckpoint] <br /> |
| `snapshotRef` _string_ | SnapshotRef names an existing snapshot in the same namespace as the PodCliqueSet.<br />It names a PodGroupSnapshot for a scaling group or a PodSnapshot for a standalone PodClique.<br />If omitted, Grove manages capture automatically. |  | MaxLength: 253 <br />MinLength: 1 <br /> |
| `captureDeadlineSeconds` _integer_ | CaptureDeadlineSeconds bounds an automatic capture. If omitted, Grove chooses the deadline. |  | Minimum: 1 <br /> |


#### SnapshotStartupPolicy

_Underlying type:_ _string_

SnapshotStartupPolicy determines how a replica starts while its snapshot is pending.

_Validation:_
- Enum: [Immediate WaitForCheckpoint]

_Appears in:_
- [PodCliqueSnapshot](#podcliquesnapshot)
- [SnapshotPolicy](#snapshotpolicy)

| Field | Description |
| --- | --- |
| `Immediate` | SnapshotStartupImmediate allows replicas to start cold while they wait for a snapshot.<br /> |
| `WaitForCheckpoint` | SnapshotStartupWaitForCheckpoint waits for a ready snapshot before creating restore Pods.<br /> |


#### TopologyConstraint



TopologyConstraint defines topology placement requirements.



_Appears in:_
- [PodCliqueScalingGroupConfig](#podcliquescalinggroupconfig)
- [PodCliqueSetTemplateSpec](#podcliquesettemplatespec)
- [PodCliqueTemplateSpec](#podcliquetemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `topologyName` _string_ | TopologyName is the name of the ClusterTopologyBinding resource to use for topology-aware scheduling.<br />Setting TopologyName may be optional if the name can be inherited from a higher level scope.<br />When TopologyName is specified at a PCS/PCSG/PCLQ resource constraint, it will also be inherited<br />as the default ClusterTopologyBinding name on all sub-resources, unless overridden by another TopologyName<br />at a sub-resource.<br />For example, setting TopologyName at a PCS level makes it optional for child PCSG or PCLQ levels<br />when the sub-resources reuse the same ClusterTopologyBinding.<br />Immutable after creation. |  |  |
| `pack` _[TopologyPackConstraint](#topologypackconstraint)_ | Pack specifies topology packing constraints for each replica of the resource. |  |  |


#### TopologyDomain

_Underlying type:_ _string_

TopologyDomain is the Grove-facing identifier for a topology level in the
source-of-truth hierarchy.

_Validation:_
- MaxLength: 63
- MinLength: 1
- Pattern: `^[a-z][a-z0-9-]*$`

_Appears in:_
- [TopologyLevel](#topologylevel)
- [TopologyPackConstraint](#topologypackconstraint)

| Field | Description |
| --- | --- |
| `region` | TopologyDomainRegion represents the region level in the topology hierarchy.<br /> |
| `zone` | TopologyDomainZone represents the zone level in the topology hierarchy.<br /> |
| `datacenter` | TopologyDomainDataCenter represents the datacenter level in the topology hierarchy.<br /> |
| `block` | TopologyDomainBlock represents the block level in the topology hierarchy.<br /> |
| `rack` | TopologyDomainRack represents the rack level in the topology hierarchy.<br /> |
| `host` | TopologyDomainHost represents the host level in the topology hierarchy.<br /> |
| `numa` | TopologyDomainNuma represents the numa level in the topology hierarchy.<br /> |


#### TopologyLevel



TopologyLevel defines one level in Grove's source-of-truth topology hierarchy.
Each level maps a Grove topology domain to the node label key that a backend
topology representation should use for that level.



_Appears in:_
- [ClusterTopologyBindingSpec](#clustertopologybindingspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `domain` _[TopologyDomain](#topologydomain)_ | Domain is a platform provider-agnostic level identifier. |  | MaxLength: 63 <br />MinLength: 1 <br />Pattern: `^[a-z][a-z0-9-]*$` <br />Required: \{\} <br /> |
| `key` _string_ | Key is the node label key that identifies this topology domain.<br />Must be a valid Kubernetes label key (qualified name).<br />Examples: "topology.kubernetes.io/zone", "kubernetes.io/hostname" |  | MaxLength: 63 <br />MinLength: 1 <br />Pattern: `^(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9]/)?([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9]$` <br />Required: \{\} <br /> |


#### TopologyPackConstraint



TopologyPackConstraint defines topology pack placement requirements.



_Appears in:_
- [TopologyConstraint](#topologyconstraint)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `required` _[TopologyDomain](#topologydomain)_ | RequiredDomain specifies the required topology packing constraint of each replica of the resource.<br />The workload will not be scheduled if this constraint cannot be satisfied.<br />Must reference a domain in the topology levels defined in the selected ClusterTopologyBinding. |  | MaxLength: 63 <br />MinLength: 1 <br />Pattern: `^[a-z][a-z0-9-]*$` <br /> |
| `preferred` _[TopologyDomain](#topologydomain)_ | PreferredDomain specifies a preferred best-effort topology domain.<br />If the constraint cannot be satisfied, the workload is scheduled anyway. |  | MaxLength: 63 <br />MinLength: 1 <br />Pattern: `^[a-z][a-z0-9-]*$` <br /> |


#### UpdateStrategyType

_Underlying type:_ _string_

UpdateStrategyType defines the type of update strategy for PodCliqueSet.

_Validation:_
- Enum: [Coherent RollingRecreate OnDelete]

_Appears in:_
- [PodCliqueSetUpdateStrategy](#podcliquesetupdatestrategy)

| Field | Description |
| --- | --- |
| `Coherent` | CoherentStrategy indicates that replicas will be updated in Minimal Viable Units —<br />MinAvailable replicas of each updated standalone PodClique plus MinAvailable replicas of each<br />updated PodCliqueScalingGroup — scheduled atomically as a new PodGang. This guarantees<br />that pods forming a minimum-viable serving unit are always version-compatible.<br /> |
| `RollingRecreate` | RollingRecreateStrategy indicates that replicas will be progressively<br />deleted and recreated one at a time, when templates change. This applies to<br />both pods (for standalone PodCliques) and replicas of PodCliqueScalingGroups.<br />RollingRecreateStrategy qualifies as a rolling update strategy in Grove since<br />it handles the orchestration entirely by itself.<br />This is the default update strategy.<br /> |
| `OnDelete` | OnDeleteStrategy indicates that replicas will only be updated when<br />they are manually deleted. Changes to templates do not automatically<br />trigger replica deletions.<br /> |



## operator.config.grove.io/v1alpha1

Package v1alpha1 is the deprecated operator.config.grove.io/v1alpha1 configuration API. The operator still
accepts it and converts it to operator.config.grove.io/v1beta1.



#### AuthorizerConfig



AuthorizerConfig defines the configuration for the authorizer admission webhook.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `enabled` _boolean_ | Enabled indicates whether the authorizer is enabled. |  |  |
| `exemptServiceAccountUserNames` _string array_ | ExemptServiceAccountUserNames is a list of service account usernames that are exempt from authorizer checks.<br />Each service account username name in ExemptServiceAccountUserNames should be of the following format:<br />system:serviceaccount:<namespace>:<service-account-name>. ServiceAccounts are represented in this<br />format when checking the username in authenticationv1.UserInfo.Name. |  |  |


#### CertProvisionMode

_Underlying type:_ _string_

CertProvisionMode defines how webhook certificates are provisioned.

_Validation:_
- Enum: [auto manual]

_Appears in:_
- [WebhookServer](#webhookserver)

| Field | Description |
| --- | --- |
| `auto` | CertProvisionModeAuto enables automatic certificate generation and management via cert-controller.<br />cert-controller automatically generates self-signed certificates and stores them in the Secret.<br /> |
| `manual` | CertProvisionModeManual expects certificates to be provided externally (e.g., by cert-manager, cluster admin).<br /> |


#### ClientConnectionConfiguration



ClientConnectionConfiguration defines the configuration for constructing a client.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `qps` _float_ | QPS controls the number of queries per second allowed for this connection. |  |  |
| `burst` _integer_ | Burst allows extra queries to accumulate when a client is exceeding its rate. |  |  |
| `contentType` _string_ | ContentType is the content type used when sending data to the server from this client. |  |  |
| `acceptContentTypes` _string_ | AcceptContentTypes defines the Accept header sent by clients when connecting to the server,<br />overriding the default value of 'application/json'. This field will control all connections<br />to the server used by a particular client. |  |  |


#### ControllerConfiguration



ControllerConfiguration defines the configuration for the controllers.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `podCliqueSet` _[PodCliqueSetControllerConfiguration](#podcliquesetcontrollerconfiguration)_ | PodCliqueSet is the configuration for the PodCliqueSet controller. |  |  |
| `podClique` _[PodCliqueControllerConfiguration](#podcliquecontrollerconfiguration)_ | PodClique is the configuration for the PodClique controller. |  |  |
| `podCliqueScalingGroup` _[PodCliqueScalingGroupControllerConfiguration](#podcliquescalinggroupcontrollerconfiguration)_ | PodCliqueScalingGroup is the configuration for the PodCliqueScalingGroup controller. |  |  |
| `podGang` _[PodGangControllerConfiguration](#podgangcontrollerconfiguration)_ | PodGang is the configuration for the PodGang controller. |  |  |


#### DebuggingConfiguration



DebuggingConfiguration defines the configuration for debugging.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `enableProfiling` _boolean_ | EnableProfiling enables profiling via host:port/debug/pprof/ endpoints. |  |  |
| `pprofBindHost` _string_ | PprofBindHost is the host/IP that the pprof HTTP server binds to.<br />Defaults to 127.0.0.1 (loopback-only). Set to 0.0.0.0 to allow external<br />scraping (e.g. Pyroscope). Supports IPv6 addresses (e.g. "::1"). |  |  |
| `pprofBindPort` _integer_ | PprofBindPort is the port that the pprof HTTP server binds to.<br />Defaults to 2753. |  |  |








#### LeaderElectionConfiguration



LeaderElectionConfiguration defines the configuration for the leader election.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `enabled` _boolean_ | Enabled specifies whether leader election is enabled. Set this<br />to true when running replicated instances of the operator for high availability. |  |  |
| `leaseDuration` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | LeaseDuration is the duration that non-leader candidates will wait<br />after observing a leadership renewal until attempting to acquire<br />leadership of the occupied but un-renewed leader slot. This is effectively the<br />maximum duration that a leader can be stopped before it is replaced<br />by another candidate. This is only applicable if leader election is<br />enabled. |  |  |
| `renewDeadline` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | RenewDeadline is the interval between attempts by the acting leader to<br />renew its leadership before it stops leading. This must be less than or<br />equal to the lease duration.<br />This is only applicable if leader election is enabled. |  |  |
| `retryPeriod` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | RetryPeriod is the duration leader elector clients should wait<br />between attempting acquisition and renewal of leadership.<br />This is only applicable if leader election is enabled. |  |  |
| `resourceLock` _string_ | ResourceLock determines which resource lock to use for leader election.<br />This is only applicable if leader election is enabled. |  |  |
| `resourceName` _string_ | ResourceName determines the name of the resource that leader election<br />will use for holding the leader lock.<br />This is only applicable if leader election is enabled. |  |  |
| `resourceNamespace` _string_ | ResourceNamespace determines the namespace in which the leader<br />election resource will be created.<br />This is only applicable if leader election is enabled. |  |  |


#### LogFormat

_Underlying type:_ _string_

LogFormat defines the format of the log.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description |
| --- | --- |
| `json` | LogFormatJSON is the JSON log format.<br /> |
| `text` | LogFormatText is the text log format.<br /> |


#### LogLevel

_Underlying type:_ _string_

LogLevel defines the log level.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description |
| --- | --- |
| `debug` | DebugLevel is the debug log level, i.e. the most verbose.<br /> |
| `info` | InfoLevel is the default log level.<br /> |
| `error` | ErrorLevel is a log level where only errors are logged.<br /> |


#### NetworkAcceleration



NetworkAcceleration defines the configuration for network acceleration features.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `autoMNNVLEnabled` _boolean_ | AutoMNNVLEnabled indicates whether automatic MNNVL (Multi-Node NVLink) support is enabled.<br />When enabled, the operator will automatically create and manage ComputeDomain resources<br />for GPU workloads. If the cluster doesn't have the NVIDIA DRA driver installed,<br />the operator will exit with a non-zero exit code.<br />Default: false |  |  |




#### PodCliqueControllerConfiguration



PodCliqueControllerConfiguration defines the configuration for the PodClique controller.



_Appears in:_
- [ControllerConfiguration](#controllerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `concurrentSyncs` _integer_ | ConcurrentSyncs is the number of workers used for the controller to concurrently work on events. |  |  |


#### PodCliqueScalingGroupControllerConfiguration



PodCliqueScalingGroupControllerConfiguration defines the configuration for the PodCliqueScalingGroup controller.



_Appears in:_
- [ControllerConfiguration](#controllerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `concurrentSyncs` _integer_ | ConcurrentSyncs is the number of workers used for the controller to concurrently work on events. |  |  |


#### PodCliqueSetControllerConfiguration



PodCliqueSetControllerConfiguration defines the configuration for the PodCliqueSet controller.



_Appears in:_
- [ControllerConfiguration](#controllerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `concurrentSyncs` _integer_ | ConcurrentSyncs is the number of workers used for the controller to concurrently work on events. |  |  |


#### PodGangControllerConfiguration



PodGangControllerConfiguration defines the configuration for the PodGang controller.



_Appears in:_
- [ControllerConfiguration](#controllerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `concurrentSyncs` _integer_ | ConcurrentSyncs is the number of workers used for the controller to concurrently work on events. |  |  |


#### SchedulerConfiguration



SchedulerConfiguration configures scheduler profiles and which is the default.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `profiles` _[SchedulerProfile](#schedulerprofile) array_ | Profiles is the list of scheduler profiles. Each profile has a backend name and an optional config.<br />The default-scheduler backend is always enabled to ensure that the kubernetes default scheduler is always enabled and supported.<br />Use profile name "default-scheduler" to configure or set it as default.<br />Valid profile names: "default-scheduler", "kai-scheduler", "kueue", "volcano", "lpx-scheduler".<br />Use defaultProfileName to designate the default backend. |  |  |
| `defaultProfileName` _string_ | DefaultProfileName is the name of the default scheduler profile. If unset, defaulting sets it to "default-scheduler"<br />which is the kubernetes default scheduler. |  |  |


#### SchedulerName

_Underlying type:_ _string_

SchedulerName defines the name of the scheduler backend (used in OperatorConfiguration scheduler.profiles[].name).



_Appears in:_
- [SchedulerProfile](#schedulerprofile)

| Field | Description |
| --- | --- |
| `kai-scheduler` | SchedulerNameKai is the KAI scheduler backend.<br /> |
| `kueue` | SchedulerNameKueue is the Kueue plain Pod integration backend.<br /> |
| `default-scheduler` | SchedulerNameKube is the profile name for the Kubernetes default scheduler in OperatorConfiguration.<br /> |
| `volcano` | SchedulerNameVolcano is the Volcano scheduler backend. It supports gang scheduling via Volcano PodGroup.<br /> |
| `lpx-scheduler` | SchedulerNameLPX is the LPX scheduler backend.<br /> |


#### SchedulerProfile



SchedulerProfile defines a scheduler backend profile with optional backend-specific config.



_Appears in:_
- [SchedulerConfiguration](#schedulerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _[SchedulerName](#schedulername)_ | Name is the scheduler profile name.<br />For the Kubernetes default scheduler use the standard "default-scheduler".<br />Ensure that the name chosen is a valid scheduler name. The name will also be directly set in `Pod.Spec.SchedulerName`. |  | Enum: [kai-scheduler kueue default-scheduler volcano lpx-scheduler] <br />Required: \{\} <br /> |
| `config` _[RawExtension](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#rawextension-runtime-pkg)_ | Config holds backend-specific options. The operator unmarshals it into the config type for this backend (see backend config types). |  |  |


#### Server



Server contains information for HTTP(S) server configuration.



_Appears in:_
- [ServerConfiguration](#serverconfiguration)
- [WebhookServer](#webhookserver)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `bindAddress` _string_ | BindAddress is the IP address on which to listen for the specified port. |  |  |
| `port` _integer_ | Port is the port on which to serve requests. |  |  |


#### ServerConfiguration



ServerConfiguration defines the configuration for the HTTP(S) servers.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `webhooks` _[WebhookServer](#webhookserver)_ | Webhooks is the configuration for the HTTP(S) webhook server. |  |  |
| `healthProbes` _[Server](#server)_ | HealthProbes is the configuration for serving the healthz and readyz endpoints. |  |  |
| `metrics` _[Server](#server)_ | Metrics is the configuration for serving the metrics endpoint. |  |  |


#### TopologyAwareSchedulingConfiguration



TopologyAwareSchedulingConfiguration defines the configuration for topology-aware scheduling.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `enabled` _boolean_ | Enabled indicates whether topology-aware scheduling is enabled. |  |  |


#### WebhookServer



WebhookServer defines the configuration for the HTTP(S) webhook server.



_Appears in:_
- [ServerConfiguration](#serverconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `bindAddress` _string_ | BindAddress is the IP address on which to listen for the specified port. |  |  |
| `port` _integer_ | Port is the port on which to serve requests. |  |  |
| `serverCertDir` _string_ | ServerCertDir is the directory containing the server certificate and key. |  |  |
| `secretName` _string_ | SecretName is the name of the Kubernetes Secret containing webhook certificates.<br />The Secret must contain tls.crt, tls.key, and ca.crt. | grove-webhook-server-cert |  |
| `certProvisionMode` _[CertProvisionMode](#certprovisionmode)_ | CertProvisionMode controls how webhook certificates are provisioned. | auto | Enum: [auto manual] <br /> |



## operator.config.grove.io/v1beta1




#### AuthorizerConfig



AuthorizerConfig defines the configuration for the authorizer admission webhook.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `enabled` _boolean_ | Enabled indicates whether the authorizer is enabled. |  |  |
| `exemptServiceAccountUserNames` _string array_ | ExemptServiceAccountUserNames is a list of service account usernames that are exempt from authorizer checks.<br />Each service account username name in ExemptServiceAccountUserNames should be of the following format:<br />system:serviceaccount:<namespace>:<service-account-name>. ServiceAccounts are represented in this<br />format when checking the username in authenticationv1.UserInfo.Name. |  |  |


#### CertProvisionMode

_Underlying type:_ _string_

CertProvisionMode defines how webhook certificates are provisioned.

_Validation:_
- Enum: [auto manual]

_Appears in:_
- [WebhookServer](#webhookserver)

| Field | Description |
| --- | --- |
| `auto` | CertProvisionModeAuto enables automatic certificate generation and management via cert-controller.<br />cert-controller automatically generates self-signed certificates and stores them in the Secret.<br /> |
| `manual` | CertProvisionModeManual expects certificates to be provided externally (e.g., by cert-manager, cluster admin).<br /> |


#### ClientConnectionConfiguration



ClientConnectionConfiguration defines the configuration for constructing a client.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `qps` _float_ | QPS controls the number of queries per second allowed for this connection. |  |  |
| `burst` _integer_ | Burst allows extra queries to accumulate when a client is exceeding its rate. |  |  |
| `contentType` _string_ | ContentType is the content type used when sending data to the server from this client. |  |  |
| `acceptContentTypes` _string_ | AcceptContentTypes defines the Accept header sent by clients when connecting to the server,<br />overriding the default value of 'application/json'. This field will control all connections<br />to the server used by a particular client. |  |  |


#### ControllerConfiguration



ControllerConfiguration defines the configuration for the controllers.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `podCliqueSet` _[PodCliqueSetControllerConfiguration](#podcliquesetcontrollerconfiguration)_ | PodCliqueSet is the configuration for the PodCliqueSet controller. |  |  |
| `podClique` _[PodCliqueControllerConfiguration](#podcliquecontrollerconfiguration)_ | PodClique is the configuration for the PodClique controller. |  |  |
| `podCliqueScalingGroup` _[PodCliqueScalingGroupControllerConfiguration](#podcliquescalinggroupcontrollerconfiguration)_ | PodCliqueScalingGroup is the configuration for the PodCliqueScalingGroup controller. |  |  |
| `podGang` _[PodGangControllerConfiguration](#podgangcontrollerconfiguration)_ | PodGang is the configuration for the PodGang controller. |  |  |


#### DebuggingConfiguration



DebuggingConfiguration defines the configuration for debugging.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `enableProfiling` _boolean_ | EnableProfiling enables profiling via host:port/debug/pprof/ endpoints. |  |  |
| `pprofBindHost` _string_ | PprofBindHost is the host/IP that the pprof HTTP server binds to.<br />Defaults to 127.0.0.1 (loopback-only). Set to 0.0.0.0 to allow external<br />scraping (e.g. Pyroscope). Supports IPv6 addresses (e.g. "::1"). |  |  |
| `pprofBindPort` _integer_ | PprofBindPort is the port that the pprof HTTP server binds to.<br />Defaults to 2753. |  |  |








#### LeaderElectionConfiguration



LeaderElectionConfiguration defines the configuration for the leader election.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `enabled` _boolean_ | Enabled specifies whether leader election is enabled. Set this<br />to true when running replicated instances of the operator for high availability. |  |  |
| `leaseDuration` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | LeaseDuration is the duration that non-leader candidates will wait<br />after observing a leadership renewal until attempting to acquire<br />leadership of the occupied but un-renewed leader slot. This is effectively the<br />maximum duration that a leader can be stopped before it is replaced<br />by another candidate. This is only applicable if leader election is<br />enabled. |  |  |
| `renewDeadline` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | RenewDeadline is the interval between attempts by the acting leader to<br />renew its leadership before it stops leading. This must be less than or<br />equal to the lease duration.<br />This is only applicable if leader election is enabled. |  |  |
| `retryPeriod` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#duration-v1-meta)_ | RetryPeriod is the duration leader elector clients should wait<br />between attempting acquisition and renewal of leadership.<br />This is only applicable if leader election is enabled. |  |  |
| `resourceLock` _string_ | ResourceLock determines which resource lock to use for leader election.<br />This is only applicable if leader election is enabled. |  |  |
| `resourceName` _string_ | ResourceName determines the name of the resource that leader election<br />will use for holding the leader lock.<br />This is only applicable if leader election is enabled. |  |  |
| `resourceNamespace` _string_ | ResourceNamespace determines the namespace in which the leader<br />election resource will be created.<br />This is only applicable if leader election is enabled. |  |  |


#### LogFormat

_Underlying type:_ _string_

LogFormat defines the format of the log.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description |
| --- | --- |
| `json` | LogFormatJSON is the JSON log format.<br /> |
| `text` | LogFormatText is the text log format.<br /> |


#### LogLevel

_Underlying type:_ _string_

LogLevel defines the log level.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description |
| --- | --- |
| `debug` | DebugLevel is the debug log level, i.e. the most verbose.<br /> |
| `info` | InfoLevel is the default log level.<br /> |
| `error` | ErrorLevel is a log level where only errors are logged.<br /> |


#### NetworkAcceleration



NetworkAcceleration defines the configuration for network acceleration features.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `autoMNNVLEnabled` _boolean_ | AutoMNNVLEnabled indicates whether automatic MNNVL (Multi-Node NVLink) support is enabled.<br />When enabled, the operator will automatically create and manage ComputeDomain resources<br />for GPU workloads. If the cluster doesn't have the NVIDIA DRA driver installed,<br />the operator will exit with a non-zero exit code.<br />Default: false |  |  |




#### PodCliqueControllerConfiguration



PodCliqueControllerConfiguration defines the configuration for the PodClique controller.



_Appears in:_
- [ControllerConfiguration](#controllerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `concurrentSyncs` _integer_ | ConcurrentSyncs is the number of workers used for the controller to concurrently work on events. |  |  |


#### PodCliqueScalingGroupControllerConfiguration



PodCliqueScalingGroupControllerConfiguration defines the configuration for the PodCliqueScalingGroup controller.



_Appears in:_
- [ControllerConfiguration](#controllerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `concurrentSyncs` _integer_ | ConcurrentSyncs is the number of workers used for the controller to concurrently work on events. |  |  |


#### PodCliqueSetControllerConfiguration



PodCliqueSetControllerConfiguration defines the configuration for the PodCliqueSet controller.



_Appears in:_
- [ControllerConfiguration](#controllerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `concurrentSyncs` _integer_ | ConcurrentSyncs is the number of workers used for the controller to concurrently work on events. |  |  |


#### PodGangControllerConfiguration



PodGangControllerConfiguration defines the configuration for the PodGang controller.



_Appears in:_
- [ControllerConfiguration](#controllerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `concurrentSyncs` _integer_ | ConcurrentSyncs is the number of workers used for the controller to concurrently work on events. |  |  |


#### SchedulerConfiguration



SchedulerConfiguration configures scheduler profiles and which is the default.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `profiles` _[SchedulerProfile](#schedulerprofile) array_ | Profiles is the list of scheduler profiles. Each profile has a backend name and an optional config.<br />The default-scheduler backend is always enabled to ensure that the kubernetes default scheduler is always enabled and supported.<br />Use profile name "default-scheduler" to configure or set it as default.<br />Valid profile names: "default-scheduler", "kai-scheduler", "kueue", "volcano", "lpx-scheduler".<br />Use defaultProfileName to designate the default backend. |  |  |
| `defaultProfileName` _string_ | DefaultProfileName is the name of the default scheduler profile. If unset, defaulting sets it to "default-scheduler"<br />which is the kubernetes default scheduler. |  |  |


#### SchedulerName

_Underlying type:_ _string_

SchedulerName defines the name of the scheduler backend (used in OperatorConfiguration scheduler.profiles[].name).



_Appears in:_
- [SchedulerProfile](#schedulerprofile)

| Field | Description |
| --- | --- |
| `kai-scheduler` | SchedulerNameKai is the KAI scheduler backend.<br /> |
| `kueue` | SchedulerNameKueue is the Kueue plain Pod integration backend.<br /> |
| `default-scheduler` | SchedulerNameKube is the profile name for the Kubernetes default scheduler in OperatorConfiguration.<br /> |
| `volcano` | SchedulerNameVolcano is the Volcano scheduler backend. It supports gang scheduling via Volcano PodGroup.<br /> |
| `lpx-scheduler` | SchedulerNameLPX is the LPX scheduler backend.<br /> |


#### SchedulerProfile



SchedulerProfile defines a scheduler backend profile with optional backend-specific config.



_Appears in:_
- [SchedulerConfiguration](#schedulerconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _[SchedulerName](#schedulername)_ | Name is the scheduler profile name.<br />For the Kubernetes default scheduler use the standard "default-scheduler".<br />Ensure that the name chosen is a valid scheduler name. The name will also be directly set in `Pod.Spec.SchedulerName`. |  | Enum: [kai-scheduler kueue default-scheduler volcano lpx-scheduler] <br />Required: \{\} <br /> |
| `config` _[RawExtension](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.33/#rawextension-runtime-pkg)_ | Config holds backend-specific options. The operator unmarshals it into the config type for this backend (see backend config types). |  |  |


#### Server



Server contains information for HTTP(S) server configuration.



_Appears in:_
- [ServerConfiguration](#serverconfiguration)
- [WebhookServer](#webhookserver)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `bindAddress` _string_ | BindAddress is the IP address on which to listen for the specified port. |  |  |
| `port` _integer_ | Port is the port on which to serve requests. |  |  |


#### ServerConfiguration



ServerConfiguration defines the configuration for the HTTP(S) servers.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `webhooks` _[WebhookServer](#webhookserver)_ | Webhooks is the configuration for the HTTP(S) webhook server. |  |  |
| `healthProbes` _[Server](#server)_ | HealthProbes is the configuration for serving the healthz and readyz endpoints. |  |  |
| `metrics` _[Server](#server)_ | Metrics is the configuration for serving the metrics endpoint. |  |  |


#### TopologyAwareSchedulingConfiguration



TopologyAwareSchedulingConfiguration defines the configuration for topology-aware scheduling.



_Appears in:_
- [OperatorConfiguration](#operatorconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `enabled` _boolean_ | Enabled indicates whether topology-aware scheduling is enabled. |  |  |


#### WebhookServer



WebhookServer defines the configuration for the HTTP(S) webhook server.



_Appears in:_
- [ServerConfiguration](#serverconfiguration)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `bindAddress` _string_ | BindAddress is the IP address on which to listen for the specified port. |  |  |
| `port` _integer_ | Port is the port on which to serve requests. |  |  |
| `serverCertDir` _string_ | ServerCertDir is the directory containing the server certificate and key. |  |  |
| `secretName` _string_ | SecretName is the name of the Kubernetes Secret containing webhook certificates.<br />The Secret must contain tls.crt, tls.key, and ca.crt. | grove-webhook-server-cert |  |
| `certProvisionMode` _[CertProvisionMode](#certprovisionmode)_ | CertProvisionMode controls how webhook certificates are provisioned. | auto | Enum: [auto manual] <br /> |


