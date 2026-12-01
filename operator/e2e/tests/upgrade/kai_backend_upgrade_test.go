//go:build e2e && e2eupgrade

// Copyright 2026 The Grove Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package upgrade

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	corev1alpha1 "github.com/ai-dynamo/grove/operator/api/core/v1alpha1"
	corev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/e2e/grove/podgroup"
	"github.com/ai-dynamo/grove/operator/e2e/grove/topology"
	"github.com/ai-dynamo/grove/operator/e2e/grove/workload"
	"github.com/ai-dynamo/grove/operator/e2e/setup"
	"github.com/ai-dynamo/grove/operator/e2e/testctx"
	kubeutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"
	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	kaischedulingv2alpha2 "github.com/kai-scheduler/KAI-scheduler/pkg/apis/scheduling/v2alpha2"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	kaiUpgradePCSName           = "kai-backend-upgrade"
	kaiReplicaPodGroupFinalizer = "kai.scheduler/pcs-replica-podgroup"
	kaiPodGroupAnnotation       = "pod-group-name"
	kaiSubGroupLabel            = "kai.scheduler/subgroup-name"
	kaiSkipPodGrouperAnnotation = "kai.scheduler/skip-podgrouper"
	kaiNonAnchorCollection      = "non-anchors"
	kaiEnabledEnv               = "E2E_SCHEDULER__KAI__ENABLED"
)

var kaiUpgradeTopologyLevels = []corev1alpha1.TopologyLevel{
	{Domain: corev1alpha1.TopologyDomainZone, Key: setup.TopologyLabelZone},
	{Domain: corev1alpha1.TopologyDomainBlock, Key: setup.TopologyLabelBlock},
	{Domain: corev1alpha1.TopologyDomainRack, Key: setup.TopologyLabelRack},
	{Domain: corev1alpha1.TopologyDomainHost, Key: setup.TopologyLabelHostname},
}

type kaiUpgradePodSnapshot struct {
	UID            types.UID
	NodeName       string
	LegacyPodGroup string
	LegacySubGroup string
}

type kaiUpgradeState struct {
	pods            map[string]kaiUpgradePodSnapshot
	legacyPodGroups map[string]types.UID
	monitorCancel   context.CancelFunc
	monitorResult   <-chan error
}

// Test_VUPG3_KAIBackendReplicaPodGroupMigration verifies both pre-epoch and epoch-based
// per-PodGang KAI PodGroups migrate in place to PCS-owned replica PodGroups. It needs a cluster with
// KAI installed, so it runs only when the cluster setup enables KAI.
func Test_VUPG3_KAIBackendReplicaPodGroupMigration(t *testing.T) {
	if os.Getenv(kaiEnabledEnv) != "true" {
		t.Skipf("KAI backend upgrade test needs a KAI-enabled cluster, set %s=true", kaiEnabledEnv)
	}
	for _, fromVersion := range []string{"v0.1.0-alpha.12-rc2", "v0.1.0-alpha.13"} {
		t.Run(fromVersion, func(t *testing.T) {
			state := &kaiUpgradeState{}
			runUpgradeTest(t, upgradeTest{
				fromVersion:     fromVersion,
				nodeWorkerCount: 8,
				prepareOpts: []testctx.TestOption{testctx.WithWorkload(&testctx.WorkloadConfig{
					Name:         kaiUpgradePCSName,
					YAMLPath:     "../../yaml/kai-backend-upgrade.yaml",
					Namespace:    "default",
					ExpectedPods: 6,
				})},
				customizeHelmValues: configureKAIUpgradeHelmValues,
				preUpgrade:          state.prepare,
				postUpgrade:         state.verify,
			})
		})
	}
}

func configureKAIUpgradeHelmValues(values map[string]any) {
	values["config"] = map[string]any{
		"leaderElection": map[string]any{"enabled": false},
		"scheduler": map[string]any{
			"defaultProfileName": "kai-scheduler",
			"profiles":           []any{map[string]any{"name": "kai-scheduler"}},
		},
		"server": map[string]any{
			"healthProbes": map[string]any{"enable": true},
		},
		"topologyAwareScheduling": map[string]any{"enabled": true},
	}
}

func (s *kaiUpgradeState) prepare(t *testing.T, tc *testctx.TestContext) {
	t.Helper()
	verifier := topology.NewTopologyVerifier(tc.Client, testctx.Logger)
	// The fromVersion operator serves only grove.io/v1alpha1.
	legacyTopology := &corev1alpha1.ClusterTopologyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "grove-topology"},
		Spec:       corev1alpha1.ClusterTopologyBindingSpec{Levels: kaiUpgradeTopologyLevels},
	}
	if err := tc.Client.Create(tc.Ctx, legacyTopology); !apierrors.IsAlreadyExists(err) {
		require.NoError(t, err, "create legacy ClusterTopologyBinding")
	}
	require.NoError(t, verifier.WaitForKAITopology(
		tc.Ctx,
		"grove-topology",
		[]string{setup.TopologyLabelZone, setup.TopologyLabelBlock, setup.TopologyLabelRack, setup.TopologyLabelHostname},
		tc.Timeout,
		tc.Interval,
	))

	_, err := tc.DeployAndVerifyWorkload()
	require.NoError(t, err, "deploy KAI upgrade workload")
	require.NoError(t, tc.WaitForPods(6), "wait for KAI upgrade workload")
	pods, legacyPodGroups := waitForLegacyKAIPodGroups(t, tc)
	s.pods = snapshotKAIUpgradePods(pods)
	s.legacyPodGroups = legacyPodGroups
	s.monitorCancel, s.monitorResult = monitorReplicaPodGroupBeforePodMigration(tc)
}

func (s *kaiUpgradeState) verify(t *testing.T, tc *testctx.TestContext) {
	t.Helper()
	waitForKAIUpgradeMigration(t, tc, s.pods)
	s.monitorCancel()
	require.NoError(t, <-s.monitorResult, "sampled Pods must not reference a missing replica PodGroup")
	waitForLegacyKAIPodGroupsToFollowPodGangs(t, tc, s.legacyPodGroups)
	waitForReplicaPodGroupTrees(t, tc, 2)

	revertOnePodToLegacyMembership(t, tc, s.pods)
	restartGroveOperator(t, tc)
	waitForKAIUpgradeMigration(t, tc, s.pods)
	waitForReplicaPodGroupTrees(t, tc, 2)

	tc.ScalePCSGAcrossAllReplicasAndWait(kaiUpgradePCSName, "workers", 2, 3, 8, 0)
	waitForReplicaPodGroupTrees(t, tc, 3)

	tc.ScalePCSGAcrossAllReplicasAndWait(kaiUpgradePCSName, "workers", 2, 1, 4, 0)
	waitForReplicaPodGroupTrees(t, tc, 1)

	manager := workload.NewWorkloadManager(tc.Client, testctx.Logger)
	require.NoError(t, manager.DeletePCSAndWait(tc.Ctx, tc.Namespace, kaiUpgradePCSName, tc.Timeout, tc.Interval))
	waitForKAIUpgradeCondition(t, tc, func(ctx context.Context) error {
		podGroups := &kaischedulingv2alpha2.PodGroupList{}
		if err := tc.Client.List(ctx, podGroups, client.InNamespace(tc.Namespace), client.MatchingLabels{
			apicommon.LabelPartOfKey: kaiUpgradePCSName,
		}); err != nil {
			return err
		}
		if len(podGroups.Items) != 0 {
			return fmt.Errorf("found %d PodGroups after PodCliqueSet deletion", len(podGroups.Items))
		}
		return nil
	})
	waitForLegacyKAIPodGroupsToFollowPodGangs(t, tc, s.legacyPodGroups)
}

func waitForLegacyKAIPodGroups(t *testing.T, tc *testctx.TestContext) ([]corev1.Pod, map[string]types.UID) {
	t.Helper()

	var pods []corev1.Pod
	var legacyPodGroups map[string]types.UID
	waitForKAIUpgradeCondition(t, tc, func(ctx context.Context) error {
		podList, err := tc.ListPods()
		if err != nil {
			return err
		}
		if len(podList.Items) != 6 {
			return fmt.Errorf("found %d Pods, expected 6", len(podList.Items))
		}

		current := map[string]types.UID{}
		for i := range podList.Items {
			pod := &podList.Items[i]
			podGroupName := pod.Annotations[kaiPodGroupAnnotation]
			podGangName := pod.Labels[apicommon.LabelPodGang]
			if podGroupName == "" || podGroupName != podGangName {
				return fmt.Errorf("Pod %s references KAI PodGroup %q, expected its PodGang %q", pod.Name, podGroupName, podGangName)
			}
			podGroup := &kaischedulingv2alpha2.PodGroup{}
			if err = tc.Client.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: podGroupName}, podGroup); err != nil {
				return err
			}
			owner := metav1.GetControllerOf(podGroup)
			if owner == nil || owner.Kind != "PodGang" || owner.Name != pod.Labels[apicommon.LabelPodGang] {
				return fmt.Errorf("legacy PodGroup %s has unexpected controller %v", podGroupName, owner)
			}
			if previous, found := current[podGroupName]; found && previous != owner.UID {
				return fmt.Errorf("legacy PodGroup %s has inconsistent PodGang identity", podGroupName)
			}
			current[podGroupName] = owner.UID
		}
		if len(current) != 4 {
			return fmt.Errorf("found %d legacy PodGroups, expected 4", len(current))
		}
		pods = append([]corev1.Pod(nil), podList.Items...)
		legacyPodGroups = current
		return nil
	})
	return pods, legacyPodGroups
}

// waitForLegacyKAIPodGroupsToFollowPodGangs verifies each per-PodGang PodGroup exists exactly as long as
// the PodGang that owned it before the upgrade.
func waitForLegacyKAIPodGroupsToFollowPodGangs(t *testing.T, tc *testctx.TestContext, legacyPodGroups map[string]types.UID) {
	t.Helper()
	require.NotEmpty(t, legacyPodGroups)
	waitForKAIUpgradeCondition(t, tc, func(ctx context.Context) error {
		for name, podGangUID := range legacyPodGroups {
			key := client.ObjectKey{Namespace: tc.Namespace, Name: name}
			podGang := &groveschedulerv1alpha1.PodGang{}
			err := tc.Client.Get(ctx, key, podGang)
			if client.IgnoreNotFound(err) != nil {
				return err
			}
			podGangExists := err == nil && podGang.UID == podGangUID && podGang.DeletionTimestamp.IsZero()

			podGroup := &kaischedulingv2alpha2.PodGroup{}
			err = tc.Client.Get(ctx, key, podGroup)
			if client.IgnoreNotFound(err) != nil {
				return err
			}
			switch {
			case podGangExists && err != nil:
				return fmt.Errorf("legacy PodGroup %s is missing while its PodGang exists", name)
			case podGangExists && !metav1.IsControlledBy(podGroup, podGang):
				return fmt.Errorf("legacy PodGroup %s is no longer controlled by its PodGang", name)
			case !podGangExists && err == nil:
				return fmt.Errorf("legacy PodGroup %s outlived its PodGang", name)
			}
		}
		return nil
	})
}

func snapshotKAIUpgradePods(pods []corev1.Pod) map[string]kaiUpgradePodSnapshot {
	snapshots := make(map[string]kaiUpgradePodSnapshot, len(pods))
	for i := range pods {
		snapshots[pods[i].Name] = kaiUpgradePodSnapshot{
			UID:            pods[i].UID,
			NodeName:       pods[i].Spec.NodeName,
			LegacyPodGroup: pods[i].Annotations[kaiPodGroupAnnotation],
			LegacySubGroup: pods[i].Labels[kaiSubGroupLabel],
		}
	}
	return snapshots
}

func waitForKAIUpgradeMigration(
	t *testing.T,
	tc *testctx.TestContext,
	snapshots map[string]kaiUpgradePodSnapshot,
) {
	t.Helper()

	pcs := &corev1beta1.PodCliqueSet{}
	require.NoError(t, tc.Client.Get(tc.Ctx, client.ObjectKey{Namespace: tc.Namespace, Name: kaiUpgradePCSName}, pcs))
	waitForKAIUpgradeCondition(t, tc, func(ctx context.Context) error {
		podGroups := &kaischedulingv2alpha2.PodGroupList{}
		if err := tc.Client.List(ctx, podGroups, client.InNamespace(tc.Namespace), client.MatchingLabels{
			apicommon.LabelPartOfKey: kaiUpgradePCSName,
		}); err != nil {
			return err
		}
		currentReplicaPodGroups := make(map[int]*kaischedulingv2alpha2.PodGroup, 2)
		for replica := range 2 {
			replicaPodGroup, err := podgroup.FilterReplicaPodGroupForPCSReplica(podGroups.Items, pcs.Name, replica)
			if err != nil {
				return err
			}
			if !metav1.IsControlledBy(replicaPodGroup, pcs) {
				return fmt.Errorf("replica PodGroup %s is not controlled by PodCliqueSet UID %s", replicaPodGroup.Name, pcs.UID)
			}
			currentReplicaPodGroups[replica] = replicaPodGroup
		}

		podList, err := tc.ListPods()
		if err != nil {
			return err
		}
		if len(podList.Items) != len(snapshots) {
			return fmt.Errorf("found %d Pods, expected %d", len(podList.Items), len(snapshots))
		}
		for i := range podList.Items {
			pod := &podList.Items[i]
			snapshot, found := snapshots[pod.Name]
			if !found || snapshot.UID != pod.UID || snapshot.NodeName != pod.Spec.NodeName {
				return fmt.Errorf("Pod %s was recreated or moved during the upgrade", pod.Name)
			}
			if pod.Status.Phase != corev1.PodRunning {
				return fmt.Errorf("Pod %s is in phase %s, expected Running", pod.Name, pod.Status.Phase)
			}
			replica, err := strconv.Atoi(pod.Labels[apicommon.LabelPodCliqueSetReplicaIndex])
			if err != nil {
				return fmt.Errorf("Pod %s has invalid replica index: %w", pod.Name, err)
			}
			replicaPodGroup := currentReplicaPodGroups[replica]
			if pod.Annotations[kaiPodGroupAnnotation] != replicaPodGroup.Name {
				return fmt.Errorf("Pod %s references PodGroup %q, expected %q", pod.Name, pod.Annotations[kaiPodGroupAnnotation], replicaPodGroup.Name)
			}
			if pod.Annotations[kaiSkipPodGrouperAnnotation] != "true" {
				return fmt.Errorf("Pod %s does not skip the KAI podgrouper", pod.Name)
			}
			if !containsLeaf(replicaPodGroup, pod.Labels[kaiSubGroupLabel]) {
				return fmt.Errorf("Pod %s references missing replica PodGroup leaf %q", pod.Name, pod.Labels[kaiSubGroupLabel])
			}
		}

		podGangs := &groveschedulerv1alpha1.PodGangList{}
		if err = tc.Client.List(ctx, podGangs, client.InNamespace(tc.Namespace), client.MatchingLabels{
			apicommon.LabelPartOfKey: kaiUpgradePCSName,
		}); err != nil {
			return err
		}
		for i := range podGangs.Items {
			if !slices.Contains(podGangs.Items[i].Finalizers, kaiReplicaPodGroupFinalizer) {
				return fmt.Errorf("PodGang %s is missing replica PodGroup finalizer", podGangs.Items[i].Name)
			}
		}

		return nil
	})
	assertNoActivePodReferencesLegacyOrMissingPodGroup(t, tc, snapshots)
}

func assertNoActivePodReferencesLegacyOrMissingPodGroup(
	t *testing.T,
	tc *testctx.TestContext,
	snapshots map[string]kaiUpgradePodSnapshot,
) {
	t.Helper()
	legacyPodGroups := make(map[string]struct{}, len(snapshots))
	for _, snapshot := range snapshots {
		legacyPodGroups[snapshot.LegacyPodGroup] = struct{}{}
	}

	podList, err := tc.ListPods()
	require.NoError(t, err)
	for i := range podList.Items {
		pod := &podList.Items[i]
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		podGroupName := pod.Annotations[kaiPodGroupAnnotation]
		require.NotEmpty(t, podGroupName, "active Pod %s must reference a PodGroup", pod.Name)
		require.NotContains(t, legacyPodGroups, podGroupName, "active Pod %s still references legacy PodGroup %s", pod.Name, podGroupName)
		err = tc.Client.Get(tc.Ctx, client.ObjectKey{Namespace: pod.Namespace, Name: podGroupName}, &kaischedulingv2alpha2.PodGroup{})
		require.NoError(t, err, "active Pod %s references missing PodGroup %s", pod.Name, podGroupName)
	}
}

// monitorReplicaPodGroupBeforePodMigration samples the Pods every 100ms and reports a Pod that references
// a replica PodGroup that does not exist. A gap shorter than one sample is not detected.
func monitorReplicaPodGroupBeforePodMigration(tc *testctx.TestContext) (context.CancelFunc, <-chan error) {
	ctx, cancel := context.WithCancel(tc.Ctx)
	result := make(chan error, 1)
	go func() {
		defer close(result)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		samples := 0
		for {
			select {
			case <-ctx.Done():
				if samples == 0 {
					result <- errors.New("replica PodGroup monitor could not list Pods even once")
					return
				}
				result <- nil
				return
			case <-ticker.C:
				podList, err := tc.ListPods()
				if err != nil {
					continue
				}
				samples++
				for i := range podList.Items {
					name := podList.Items[i].Annotations[kaiPodGroupAnnotation]
					if !strings.HasPrefix(name, "grove-"+kaiUpgradePCSName+"-") {
						continue
					}
					err = tc.Client.Get(ctx, client.ObjectKey{Namespace: tc.Namespace, Name: name}, &kaischedulingv2alpha2.PodGroup{})
					if apierrors.IsNotFound(err) {
						result <- fmt.Errorf("Pod %s referenced replica PodGroup %s before it existed", podList.Items[i].Name, name)
						return
					}
				}
			}
		}
	}()
	return cancel, result
}

func revertOnePodToLegacyMembership(t *testing.T, tc *testctx.TestContext, snapshots map[string]kaiUpgradePodSnapshot) {
	t.Helper()
	podList, err := tc.ListPods()
	require.NoError(t, err)
	sort.Slice(podList.Items, func(i, j int) bool { return podList.Items[i].Name < podList.Items[j].Name })
	require.NotEmpty(t, podList.Items)
	pod := &podList.Items[0]
	snapshot := snapshots[pod.Name]
	before := pod.DeepCopy()
	pod.Annotations[kaiPodGroupAnnotation] = snapshot.LegacyPodGroup
	delete(pod.Annotations, kaiSkipPodGrouperAnnotation)
	if snapshot.LegacySubGroup == "" {
		delete(pod.Labels, kaiSubGroupLabel)
	} else {
		pod.Labels[kaiSubGroupLabel] = snapshot.LegacySubGroup
	}
	require.NoError(t, tc.Client.Patch(tc.Ctx, pod, client.MergeFrom(before)))
}

func restartGroveOperator(t *testing.T, tc *testctx.TestContext) {
	t.Helper()
	podList := &corev1.PodList{}
	// The upgraded operator can be ready while the old rollout Pod is still terminating.
	waitForKAIUpgradeCondition(t, tc, func(ctx context.Context) error {
		if err := tc.Client.List(ctx, podList, client.InNamespace(setup.OperatorNamespace), setup.OperatorPodLabels); err != nil {
			return err
		}
		if len(podList.Items) != 1 || !podList.Items[0].DeletionTimestamp.IsZero() || !kubeutils.IsPodReady(&podList.Items[0]) {
			return fmt.Errorf("waiting for a single ready Grove operator Pod before restart")
		}
		return nil
	})
	oldUID := podList.Items[0].UID
	require.NoError(t, tc.Client.Delete(tc.Ctx, &podList.Items[0]))

	waitForKAIUpgradeCondition(t, tc, func(ctx context.Context) error {
		current := &corev1.PodList{}
		if err := tc.Client.List(ctx, current, client.InNamespace(setup.OperatorNamespace), setup.OperatorPodLabels); err != nil {
			return err
		}
		for i := range current.Items {
			if current.Items[i].UID != oldUID && current.Items[i].DeletionTimestamp.IsZero() && kubeutils.IsPodReady(&current.Items[i]) {
				return nil
			}
		}
		return fmt.Errorf("replacement Grove operator Pod is not ready")
	})
}

// waitForReplicaPodGroupTrees verifies the exact subgroup tree of both replica PodGroups for the given
// number of "workers" replicas, and that every Pod runs under the leaf of its own PodClique.
func waitForReplicaPodGroupTrees(t *testing.T, tc *testctx.TestContext, workersReplicas int) {
	t.Helper()
	verifier := podgroup.NewPodGroupVerifier(tc.Client, testctx.Logger)
	waitForKAIUpgradeCondition(t, tc, func(ctx context.Context) error {
		podGroups := &kaischedulingv2alpha2.PodGroupList{}
		if err := tc.Client.List(ctx, podGroups, client.InNamespace(tc.Namespace), client.MatchingLabels{
			apicommon.LabelPartOfKey: kaiUpgradePCSName,
		}); err != nil {
			return err
		}
		podList, err := tc.ListPods()
		if err != nil {
			return err
		}
		if expected := 2 * (1 + workersReplicas); len(podList.Items) != expected {
			return fmt.Errorf("found %d Pods, expected %d", len(podList.Items), expected)
		}

		for replica := range 2 {
			replicaPodGroup, err := podgroup.FilterReplicaPodGroupForPCSReplica(podGroups.Items, kaiUpgradePCSName, replica)
			if err != nil {
				return err
			}
			baseSubGroups := []podgroup.ExpectedSubGroup{
				podgroup.CreateExpectedStandalonePCLQSubGroup(kaiUpgradePCSName, replica, "router", 1, setup.TopologyLabelHostname),
				podgroup.CreateExpectedPCSGParentSubGroup(kaiUpgradePCSName, replica, "workers", 0, setup.TopologyLabelRack),
				podgroup.CreateExpectedPCLQInPCSGSubGroup(kaiUpgradePCSName, replica, "workers", 0, "worker", 1, setup.TopologyLabelHostname),
			}
			scaledPCSGs := make([]podgroup.ScaledPCSGConfig, 0, workersReplicas-1)
			for workersReplica := 1; workersReplica < workersReplicas; workersReplica++ {
				scaledPCSGs = append(scaledPCSGs, podgroup.ScaledPCSGConfig{
					PCSGName:    "workers",
					PCSGReplica: workersReplica,
					CliqueConfigs: []podgroup.PCSGCliqueConfig{
						{Name: "worker", PodCount: 1, Constraint: setup.TopologyLabelHostname},
					},
					Constraint: setup.TopologyLabelRack,
				})
			}
			if err = verifier.VerifyReplicaPodGroupTopology(
				replicaPodGroup, kaiUpgradePCSName, replica, setup.TopologyLabelBlock, "", baseSubGroups, scaledPCSGs,
			); err != nil {
				return err
			}
			if err = verifyPodsOnOwnLeaves(podList.Items, replicaPodGroup, replica, workersReplicas); err != nil {
				return err
			}
		}
		return nil
	})
}

func verifyPodsOnOwnLeaves(pods []corev1.Pod, replicaPodGroup *kaischedulingv2alpha2.PodGroup, replica, workersReplicas int) error {
	nonAnchorPodCliques := map[string]bool{
		fmt.Sprintf("%s-%d-router", kaiUpgradePCSName, replica): false,
	}
	for workersReplica := range workersReplicas {
		name := fmt.Sprintf("%s-%d-workers-%d-worker", kaiUpgradePCSName, replica, workersReplica)
		nonAnchorPodCliques[name] = workersReplica > 0
	}
	subGroups := make(map[string]kaischedulingv2alpha2.SubGroup, len(replicaPodGroup.Spec.SubGroups))
	for _, subGroup := range replicaPodGroup.Spec.SubGroups {
		subGroups[subGroup.Name] = subGroup
	}

	found := 0
	for i := range pods {
		pod := &pods[i]
		if pod.Labels[apicommon.LabelPodCliqueSetReplicaIndex] != strconv.Itoa(replica) {
			continue
		}
		found++
		if pod.Status.Phase != corev1.PodRunning {
			return fmt.Errorf("Pod %s is in phase %s, expected Running", pod.Name, pod.Status.Phase)
		}
		if pod.Annotations[kaiPodGroupAnnotation] != replicaPodGroup.Name {
			return fmt.Errorf("Pod %s references PodGroup %q, expected %q", pod.Name, pod.Annotations[kaiPodGroupAnnotation], replicaPodGroup.Name)
		}
		podClique := pod.Labels[apicommon.LabelPodClique]
		nonAnchor, known := nonAnchorPodCliques[podClique]
		if !known {
			return fmt.Errorf("Pod %s belongs to unexpected PodClique %q", pod.Name, podClique)
		}
		leafName := pod.Labels[kaiSubGroupLabel]
		leaf, ok := subGroups[leafName]
		if !ok || leaf.MinMember == nil || !strings.HasPrefix(leafName, podClique+"-") {
			return fmt.Errorf("Pod %s of PodClique %s is on subgroup %q, which is not the leaf of its PodClique", pod.Name, podClique, leafName)
		}

		top := leaf
		for top.Parent != nil {
			parent, ok := subGroups[*top.Parent]
			if !ok {
				return fmt.Errorf("subgroup %s references missing parent %q", top.Name, *top.Parent)
			}
			top = parent
		}
		if nonAnchor && top.Name != kaiNonAnchorCollection {
			return fmt.Errorf("Pod %s is under top-level subgroup %q, expected %q", pod.Name, top.Name, kaiNonAnchorCollection)
		}
		if !nonAnchor && !strings.HasPrefix(top.Name, "podgang-") {
			return fmt.Errorf("Pod %s is under top-level subgroup %q, expected the Anchor branch", pod.Name, top.Name)
		}
	}
	if expected := 1 + workersReplicas; found != expected {
		return fmt.Errorf("found %d Pods in replica %d, expected %d", found, replica, expected)
	}
	return nil
}

func containsLeaf(podGroup *kaischedulingv2alpha2.PodGroup, name string) bool {
	for _, subGroup := range podGroup.Spec.SubGroups {
		if subGroup.Name == name && subGroup.MinMember != nil {
			return true
		}
	}
	return false
}

func waitForKAIUpgradeCondition(t *testing.T, tc *testctx.TestContext, check func(context.Context) error) {
	t.Helper()

	var lastErr error
	err := wait.PollUntilContextTimeout(tc.Ctx, tc.Interval, tc.Timeout, true, func(ctx context.Context) (bool, error) {
		lastErr = check(ctx)
		return lastErr == nil, nil
	})
	require.NoError(t, errors.Join(err, lastErr))
}
