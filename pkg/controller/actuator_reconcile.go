// SPDX-FileCopyrightText: Contributors to the Gardener project
//
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	extensionsconfig "github.com/gardener/gardener/extensions/pkg/apis/config/v1alpha1"
	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	"github.com/gardener/gardener/extensions/pkg/util"
	gardencorev1beta1helper "github.com/gardener/gardener/pkg/api/core/v1beta1/helper"
	"github.com/gardener/gardener/pkg/api/extensions/validation"
	"github.com/gardener/gardener/pkg/apis/core"
	"github.com/gardener/gardener/pkg/apis/core/v1beta1"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	gardenerkubernetes "github.com/gardener/gardener/pkg/client/kubernetes"
	"github.com/gardener/gardener/pkg/utils/chart"
	"github.com/gardener/gardener/pkg/utils/managedresources"
	versionutils "github.com/gardener/gardener/pkg/utils/version"
	"github.com/go-logr/logr"
	monitoringv1alpha1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/gardener/gardener-extension-networking-calico/charts"
	calicov1alpha1 "github.com/gardener/gardener-extension-networking-calico/pkg/apis/calico/v1alpha1"
	calicov1alpha1helper "github.com/gardener/gardener-extension-networking-calico/pkg/apis/calico/v1alpha1/helper"
	apisconfig "github.com/gardener/gardener-extension-networking-calico/pkg/apis/config"
	"github.com/gardener/gardener-extension-networking-calico/pkg/apiserverendpoints"
	"github.com/gardener/gardener-extension-networking-calico/pkg/calico"
	chartspkg "github.com/gardener/gardener-extension-networking-calico/pkg/charts"
	"github.com/gardener/gardener-extension-networking-calico/pkg/features"
)

const (
	// CalicoConfigManagedResourceName is the name of the managed resource of networking calico
	CalicoConfigManagedResourceName = "extension-networking-calico-config"
)

var (
	daemonSetScheme  = runtime.NewScheme()
	daemonSetDecoder runtime.Decoder
)

func init() {
	utilruntime.Must(appsv1.AddToScheme(daemonSetScheme))
	daemonSetDecoder = serializer.NewCodecFactory(daemonSetScheme).UniversalDeserializer()
}

func applyMonitoringConfig(ctx context.Context, seedClient client.Client, chartApplier gardenerkubernetes.ChartApplier, network *extensionsv1alpha1.Network, deleteChart bool) error {
	calicoControlPlaneMonitoringChart := &chart.Chart{
		Name:       calico.MonitoringName,
		EmbeddedFS: charts.InternalChart,
		Path:       calico.CalicoMonitoringChartPath,
		Objects: []*chart.Object{
			{
				Type: &corev1.ConfigMap{},
				Name: calico.MonitoringName,
			},
			{
				Type: &corev1.ConfigMap{},
				Name: "calico-dashboards",
			},
			{
				Type: &monitoringv1alpha1.ScrapeConfig{},
				Name: "shoot-calico-felix",
			},
			{
				Type: &monitoringv1alpha1.ScrapeConfig{},
				Name: "shoot-calico-typha",
			},
			{
				Type: &monitoringv1alpha1.ScrapeConfig{},
				Name: "shoot-calico-bird",
			},
		},
	}

	if deleteChart {
		return client.IgnoreNotFound(calicoControlPlaneMonitoringChart.Delete(ctx, seedClient, network.Namespace))
	}

	typhaEnabled := true
	birdEnabled := false
	if network.Spec.ProviderConfig != nil && network.Spec.ProviderConfig.Raw != nil {
		networkConfig, err := calicov1alpha1helper.CalicoNetworkConfigFromNetworkResource(network)
		if err != nil {
			return err
		}
		typhaEnabled = networkConfig.Typha == nil || networkConfig.Typha.Enabled
		birdEnabled = networkConfig.BirdExporter != nil && networkConfig.BirdExporter.Enabled
	}

	if err := calicoControlPlaneMonitoringChart.Apply(ctx, chartApplier, network.Namespace, nil, "", "", map[string]interface{}{
		"typha": map[string]interface{}{"enabled": typhaEnabled},
		"bird":  map[string]interface{}{"enabled": birdEnabled},
	}); err != nil {
		return err
	}

	// Applying the chart only creates or updates the objects it currently renders; a disabled component renders an
	// empty template, so its previously created ScrapeConfig is not pruned. Delete those orphaned objects explicitly.
	disabledScrapeConfigs := map[string]bool{
		"shoot-calico-typha": !typhaEnabled,
		"shoot-calico-bird":  !birdEnabled,
	}
	for _, o := range calicoControlPlaneMonitoringChart.Objects {
		if disabledScrapeConfigs[o.Name] {
			if err := client.IgnoreNotFound(o.Delete(ctx, seedClient, network.Namespace)); err != nil {
				return err
			}
		}
	}

	return nil
}

// Reconcile implements Network.Actuator.
func (a *actuator) Reconcile(ctx context.Context, log logr.Logger, network *extensionsv1alpha1.Network, cluster *extensionscontroller.Cluster) error {
	if errList := validation.ValidateNetwork(network); len(errList) != 0 {
		return fmt.Errorf("invalid network resource: %w", errList.ToAggregate())
	}
	var (
		networkConfig *calicov1alpha1.NetworkConfig
		err           error
	)

	ipFamilies := slices.Clone(network.Spec.IPFamilies)

	if network.Spec.ProviderConfig != nil {
		networkConfig, err = calicov1alpha1helper.CalicoNetworkConfigFromNetworkResource(network)
		if err != nil {
			return err
		}

		// Convert ipFamilies to core.IPFamily for validation
		coreIPFamilies := make([]core.IPFamily, len(ipFamilies))
		for i, ipFamily := range ipFamilies {
			coreIPFamilies[i] = core.IPFamily(ipFamily)
		}

		if err := ValidateNetworkConfig(networkConfig, coreIPFamilies); err != nil {
			return err
		}
	}

	if condition := gardencorev1beta1helper.GetCondition(cluster.Shoot.Status.Constraints, v1beta1.ShootDualStackNodesMigrationReady); condition != nil && condition.Status != v1beta1.ConditionTrue {
		if len(ipFamilies) > 1 {
			ipFamilies = ipFamilies[:1]
		}
	}

	if networkConfig == nil {
		networkConfig = &calicov1alpha1.NetworkConfig{}
	}

	if slices.Contains(ipFamilies, extensionsv1alpha1.IPFamilyIPv4) {
		if networkConfig.IPv4 == nil {
			networkConfig.IPv4 = &calicov1alpha1.IPv4{}
		}
	}
	if slices.Contains(ipFamilies, extensionsv1alpha1.IPFamilyIPv6) {
		if networkConfig.IPv6 == nil {
			networkConfig.IPv6 = &calicov1alpha1.IPv6{}
		}
	}

	if cluster.Shoot.Spec.Networking != nil && cluster.Shoot.Spec.Networking.Nodes != nil && len(*cluster.Shoot.Spec.Networking.Nodes) > 0 {
		autodetectionMode := fmt.Sprintf("cidr=%s", *cluster.Shoot.Spec.Networking.Nodes)
		setAutoDetectionMethod(networkConfig, ipFamilies, autodetectionMode)

		if cluster.Shoot.Status.Networking != nil && cluster.Shoot.Status.Networking.Nodes != nil && len(cluster.Shoot.Status.Networking.Nodes) > 0 {
			ipv4Nodes, ipv6Nodes, err := segregateNodeCIDRs(cluster.Shoot.Status.Networking.Nodes)
			if err != nil {
				return err
			}

			autodetectionMode = updateAutoDetectionMode(ipv4Nodes)
			setAutoDetectionMethod(networkConfig, ipFamilies, autodetectionMode)

			autodetectionModeV6 := updateAutoDetectionMode(ipv6Nodes)
			setAutoDetectionMethodV6(networkConfig, ipFamilies, autodetectionModeV6)
		}
	}

	shootKubernetesVersion, err := semver.NewVersion(cluster.Shoot.Spec.Kubernetes.Version)
	if err != nil {
		return fmt.Errorf("failed to parse shoot Kubernetes version %s: %w", cluster.Shoot.Spec.Kubernetes.Version, err)
	}

	newK8sGreaterEqual136, err := versionutils.CheckVersionMeetsConstraint(shootKubernetesVersion.String(), ">= 1.36")
	if err != nil {
		return fmt.Errorf("failed to check version constraint %w", err)
	}

	// MutatingAdmissionPolicy is GA (always on) starting with K8s 1.36. For earlier
	// versions it is alpha (< 1.34) or beta (>= 1.34, < 1.36). Per KEP-3136 beta APIs
	// are off by default, so 1.34 and 1.35 still require an explicit opt-in via the
	// MutatingAdmissionPolicy feature gate plus a matching runtimeConfig entry.
	mutatingAdmissionPolicyAvailable := newK8sGreaterEqual136 || isMutatingAdmissionPolicyEnabled(cluster)

	if features.FeatureGate.Enabled(features.SeamlessOverlaySwitch) && mutatingAdmissionPolicyAvailable {
		overlaySwitch, err := isOverlaySwitch(ctx, log, a.client, network)
		if err != nil {
			return fmt.Errorf("failed to detect pod overlay switch: %w", err)
		}

		if err := a.ensureNodesRoutesBeforeOverlaySwitch(ctx, log, cluster, networkConfig, overlaySwitch); err != nil {
			return err
		}
	}

	if networkConfig != nil {
		if networkConfig.Overlay != nil {
			if networkConfig.Overlay.Enabled {
				setPoolMode(networkConfig, ipFamilies, calicov1alpha1.Always)
				if networkConfig.VXLAN != nil && networkConfig.VXLAN.Enabled {
					networkConfig.Backend = (*calicov1alpha1.Backend)(ptr.To(string(calicov1alpha1.VXLan)))
				}
			} else {
				setPoolMode(networkConfig, ipFamilies, calicov1alpha1.Never)
				if networkConfig.Overlay.CreatePodRoutes != nil && *networkConfig.Overlay.CreatePodRoutes {
					networkConfig.Backend = (*calicov1alpha1.Backend)(ptr.To(string(calicov1alpha1.Bird)))
				}
			}
		} else {
			if slices.Contains(ipFamilies, extensionsv1alpha1.IPFamilyIPv6) {
				setPoolMode(networkConfig, ipFamilies, calicov1alpha1.Never)
			}
		}
	}

	if cluster.Shoot.Spec.Kubernetes.KubeProxy != nil && cluster.Shoot.Spec.Kubernetes.KubeProxy.Enabled != nil && !*cluster.Shoot.Spec.Kubernetes.KubeProxy.Enabled {
		if networkConfig == nil || networkConfig.EbpfDataplane == nil || (networkConfig.EbpfDataplane != nil && !networkConfig.EbpfDataplane.Enabled) {
			return field.Forbidden(field.NewPath("spec", "kubernetes", "kubeProxy", "enabled"), "Disabling kube-proxy is forbidden in conjunction with calico without running in ebpf dataplane")
		}
	}

	kubeProxyEnabled := true
	var kubeProxyMode *v1beta1.ProxyMode
	if cluster.Shoot.Spec.Kubernetes.KubeProxy != nil {
		if cluster.Shoot.Spec.Kubernetes.KubeProxy.Enabled != nil {
			kubeProxyEnabled = *cluster.Shoot.Spec.Kubernetes.KubeProxy.Enabled
		}
		kubeProxyMode = cluster.Shoot.Spec.Kubernetes.KubeProxy.Mode
	}

	if err := a.handleHATransition(ctx, log, network, cluster); err != nil {
		return err
	}

	// Create shoot chart renderer
	chartRenderer, err := a.chartRendererFactory.NewChartRendererForShoot(cluster.Shoot.Spec.Kubernetes.Version)
	if err != nil {
		return fmt.Errorf("could not create chart renderer for shoot '%s': %w", network.Namespace, err)
	}

	var podCIDRs []string
	if cluster.Shoot.Status.Networking != nil {
		podCIDRs = cluster.Shoot.Status.Networking.Pods
	}

	var kubeAPIServerCIDRs []string
	if a.wantsKubeAPIServerGlobalNetworkSet(cluster, networkConfig) {
		// Deliberately fails the reconciliation if the addresses cannot be determined: a GlobalNetworkSet without them
		// matches nothing, hence every policy referring to it would silently block traffic to the kube-apiserver.
		//
		// During `gardenadm init` on a self-hosted shoot, Network is reconciled before the kube-apiserver DNSRecords
		// exist. Tolerate missing addresses in that phase; once gardenadm creates the DNSRecords, the DNSRecord
		// controller triggers a Network reconciliation to deploy the GlobalNetworkSet.
		if kubeAPIServerCIDRs, err = apiserverendpoints.DetermineCIDRs(ctx, a.apiReader, a.hostResolver, network.Namespace); err != nil {
			if errors.Is(err, apiserverendpoints.ErrNoAddresses) && shouldTolerateMissingDNSRecords(cluster) {
				log.Info("Skipping kube-apiserver GlobalNetworkSet during self-hosted shoot bootstrap because DNSRecords do not publish an address yet")
			} else {
				return err
			}
		} else {
			log.Info("Adding the kube-apiserver GlobalNetworkSet to the calico chart", "nets", kubeAPIServerCIDRs)
		}
	}

	calicoChart, err := chartspkg.RenderCalicoChart(
		chartRenderer,
		network,
		networkConfig,
		cluster.Shoot.Spec.Kubernetes.Version,
		gardencorev1beta1helper.ShootWantsVerticalPodAutoscaler(cluster.Shoot),
		kubeProxyEnabled,
		kubeProxyMode,
		features.FeatureGate.Enabled(features.NonPrivilegedCalicoNode),
		cluster.Shoot.Spec.Networking.Nodes,
		podCIDRs,
		ipFamilies,
		kubeAPIServerCIDRs,
	)
	if err != nil {
		return err
	}

	data := map[string][]byte{chartspkg.CalicoConfigKey: calicoChart}
	if err := managedresources.CreateForShoot(ctx, a.client, network.Namespace, CalicoConfigManagedResourceName, "extension-networking-calico", false, data); err != nil {
		return err
	}

	if err := applyMonitoringConfig(ctx, a.client, a.chartApplier, network, false); err != nil {
		return err
	}

	return a.updateProviderStatus(ctx, network, networkConfig)
}

// handleHATransition detects a control plane transition from non-HA to HA by comparing the
// current Shoot HighAvailability spec against the last-observed state stored on the Network
// resource. When a transition is detected and Typha is enabled, it waits for the shoot API
// server watch cache to warm up and then sets
// the typha-migration-restart-at annotation so the next chart render triggers a rolling restart.
// The observed HA state is always persisted so subsequent reconciles see no change.
func (a *actuator) handleHATransition(ctx context.Context, log logr.Logger, network *extensionsv1alpha1.Network, cluster *extensionscontroller.Cluster) error {
	if extensionscontroller.IsHibernated(cluster) {
		return nil
	}

	isHA := cluster.Shoot.Spec.ControlPlane != nil &&
		cluster.Shoot.Spec.ControlPlane.HighAvailability != nil

	desiredHAAnnotation := "false"
	if isHA {
		desiredHAAnnotation = "true"
	}

	if network.Annotations[calico.AnnotationControlPlaneHA] == desiredHAAnnotation {
		return nil
	}

	typhaEnabled, err := isTyphaEnabled(network)
	if err != nil {
		return fmt.Errorf("failed to decode NetworkConfig for HA transition: %w", err)
	}
	needsTyphaRestart := network.Annotations[calico.AnnotationControlPlaneHA] == "false" && isHA && typhaEnabled
	if needsTyphaRestart {
		shootClient, err := a.getShootClient(ctx, cluster)
		if err != nil {
			return fmt.Errorf("failed to get shoot client for calico-typha restart during HA transition: %w", err)
		}
		log.Info("Control plane HA transition detected, checking shoot API server watch cache before restarting calico-typha")
		if err := ensureAPIServerWatchCacheWarm(ctx, shootClient); err != nil {
			return fmt.Errorf("shoot API server watch cache not yet warm during HA transition, retrying: %w", err)
		}
	}

	patch := client.MergeFrom(network.DeepCopy())
	if network.Annotations == nil {
		network.Annotations = map[string]string{}
	}
	network.Annotations[calico.AnnotationControlPlaneHA] = desiredHAAnnotation
	if needsTyphaRestart {
		network.Annotations[calico.AnnotationTyphaRestartedAt] = time.Now().UTC().Format(time.RFC3339)
		network.Annotations[calico.AnnotationTyphaRestartReason] = calico.TyphaRestartReasonHATransition
		log.Info("Annotating Network resource to trigger calico-typha rolling restart after HA transition")
	}
	return a.client.Patch(ctx, network, patch)
}

// wantsKubeAPIServerGlobalNetworkSet returns whether the kube-apiserver GlobalNetworkSet shall be deployed into the
// shoot: it has to be enabled, and hibernation must not be requested. gardenlet destroys the DNSRecords before the
// status reports the hibernation as complete, so a reconcile racing into this window fails on them and keeps the
// flow - and with it the status flip - from ever completing. The set is not needed anyway: a hibernated shoot runs
// no pods.
//
// When enabled only via the global operator default (not explicitly requested on the Shoot), unmanaged-infrastructure
// or DNS-less self-hosted shoots are skipped because Gardener never creates DNSRecords for them. If a Shoot explicitly
// sets kubeAPIServerGlobalNetworkSet.enabled=true without managed DNS, reconciliation fails rather than silently
// ignoring the user's configuration.
func (a *actuator) wantsKubeAPIServerGlobalNetworkSet(cluster *extensionscontroller.Cluster, networkConfig *calicov1alpha1.NetworkConfig) bool {
	return wantsKubeAPIServerGlobalNetworkSet(cluster, networkConfig, a.kubeAPIServerGlobalNetworkSetConfig)
}

func wantsKubeAPIServerGlobalNetworkSet(
	cluster *extensionscontroller.Cluster,
	networkConfig *calicov1alpha1.NetworkConfig,
	operatorConfig *apisconfig.KubeAPIServerGlobalNetworkSetConfiguration,
) bool {
	if !apiserverendpoints.Enabled(networkConfig, operatorConfig) || extensionscontroller.IsHibernationEnabled(cluster) {
		return false
	}

	explicitlyEnabled := networkConfig != nil &&
		networkConfig.KubeAPIServerGlobalNetworkSet != nil &&
		networkConfig.KubeAPIServerGlobalNetworkSet.Enabled != nil
	if !explicitlyEnabled && isSelfHostedShoot(cluster) && !hasManagedDNS(cluster.Shoot) {
		return false
	}

	return true
}

func isSelfHostedShoot(cluster *extensionscontroller.Cluster) bool {
	return cluster != nil &&
		cluster.Shoot != nil &&
		gardencorev1beta1helper.IsShootSelfHosted(cluster.Shoot.Spec.Provider.Workers)
}

func hasManagedDNS(shoot *v1beta1.Shoot) bool {
	return shoot != nil &&
		gardencorev1beta1helper.HasManagedInfrastructure(shoot) &&
		shoot.Spec.DNS != nil &&
		shoot.Spec.DNS.Domain != nil &&
		*shoot.Spec.DNS.Domain != ""
}

// shouldTolerateMissingDNSRecords reports whether missing kube-apiserver DNSRecord addresses should be tolerated
// without failing the Network reconciliation.
//
// During `gardenadm init` on a self-hosted shoot with managed DNS, Network is reconciled before the kube-apiserver
// DNSRecords exist because the pod network must be up before exposure and DNS extensions run. Once gardenadm creates
// the DNSRecords, the DNSRecord controller triggers a Network reconciliation to deploy the GlobalNetworkSet.
func shouldTolerateMissingDNSRecords(cluster *extensionscontroller.Cluster) bool {
	return isSelfHostedShoot(cluster) &&
		cluster.Shoot.Status.Gardener.Name == "gardenadm" &&
		hasManagedDNS(cluster.Shoot)
}

func setPoolMode(networkConfig *calicov1alpha1.NetworkConfig, ipFamilies []extensionsv1alpha1.IPFamily, mode calicov1alpha1.PoolMode) {
	if slices.Contains(ipFamilies, extensionsv1alpha1.IPFamilyIPv6) {
		networkConfig.IPv6.Mode = (*calicov1alpha1.PoolMode)(ptr.To(string(mode)))
	} else {
		networkConfig.IPv4.Mode = (*calicov1alpha1.PoolMode)(ptr.To(string(mode)))
	}

	if mode == calicov1alpha1.Never {
		networkConfig.Backend = (*calicov1alpha1.Backend)(ptr.To(string(calicov1alpha1.None)))
	} else {
		networkConfig.Backend = (*calicov1alpha1.Backend)(ptr.To(string(calicov1alpha1.Bird)))
	}
}

func setAutoDetectionMethod(networkConfig *calicov1alpha1.NetworkConfig, ipFamilies []extensionsv1alpha1.IPFamily, autodetectionMode string) {
	if slices.Contains(ipFamilies, extensionsv1alpha1.IPFamilyIPv4) {
		networkConfig.IPv4.AutoDetectionMethod = &autodetectionMode
	}
}

func setAutoDetectionMethodV6(networkConfig *calicov1alpha1.NetworkConfig, ipFamilies []extensionsv1alpha1.IPFamily, autodetectionModeV6 string) {
	if slices.Contains(ipFamilies, extensionsv1alpha1.IPFamilyIPv6) {
		networkConfig.IPv6.AutoDetectionMethod = &autodetectionModeV6
	}
}

func segregateNodeCIDRs(nodeCIDRs []string) ([]string, []string, error) {
	var ipv4Nodes, ipv6Nodes []string
	for _, nodeCidr := range nodeCIDRs {
		_, cidr, err := net.ParseCIDR(nodeCidr)
		if err != nil {
			return nil, nil, err
		}
		if cidr.IP.To4() != nil {
			ipv4Nodes = append(ipv4Nodes, nodeCidr)
		} else {
			ipv6Nodes = append(ipv6Nodes, nodeCidr)
		}
	}
	return ipv4Nodes, ipv6Nodes, nil
}

func updateAutoDetectionMode(nodes []string) string {
	if len(nodes) > 0 {
		return fmt.Sprintf("cidr=%s", strings.Join(nodes, ","))
	}
	return ""
}

// getShootClient creates a client for the shoot cluster
func (a *actuator) getShootClient(ctx context.Context, cluster *extensionscontroller.Cluster) (client.Client, error) {
	_, shootClient, err := util.NewClientForShoot(ctx, a.client, cluster.ObjectMeta.Name, client.Options{}, extensionsconfig.RESTOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to create shoot client: %w", err)
	}
	return shootClient, nil
}

// ensureNodesRoutesBeforeOverlaySwitch checks if all nodes have routes created before allowing overlay to be disabled
func (a *actuator) ensureNodesRoutesBeforeOverlaySwitch(ctx context.Context, log logr.Logger, cluster *extensionscontroller.Cluster, networkConfig *calicov1alpha1.NetworkConfig, overlaySwitch bool) error {
	if !overlaySwitch || extensionscontroller.IsHibernated(cluster) {
		return nil
	}

	shootClient, err := a.getShootClient(ctx, cluster)
	if err != nil {
		// Cannot access shoot cluster - we must wait before switching overlay off
		return fmt.Errorf("cannot verify node routes before overlay switch: %w", err)
	}

	allNodeRoutesCreated, err := areAllNodeRoutesCreated(ctx, log, shootClient)
	if err != nil {
		return fmt.Errorf("failed to check node route status: %w", err)
	}

	// If routes are not ready, return error to retry later
	if !allNodeRoutesCreated {
		return fmt.Errorf("waiting for routes to be created on all nodes before disabling overlay")
	}

	return nil
}

// areAllNodeRoutesCreated checks if all nodes in the shoot cluster have the NetworkUnavailable
// condition set to False with reason RouteCreated
func areAllNodeRoutesCreated(ctx context.Context, log logr.Logger, shootClient client.Client) (bool, error) {
	nodeList := &corev1.NodeList{}
	if err := shootClient.List(ctx, nodeList); err != nil {
		return false, fmt.Errorf("failed to list nodes: %w", err)
	}

	// Check each node for the NetworkUnavailable condition
	for _, node := range nodeList.Items {
		if !hasRouteCreated(node) {
			log.Info("Node does not have route created yet", "nodeName", node.Name)
			return false, nil
		}
	}

	return true, nil
}

// hasRouteCreated checks if a node has the NetworkUnavailable condition set to False with reason RouteCreated
func hasRouteCreated(node corev1.Node) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeNetworkUnavailable {
			if condition.Status == corev1.ConditionFalse && condition.Reason == "RouteCreated" {
				return true
			}
		}
	}
	return false
}

// isOverlaySwitch determines if there is a switch from overlay to non-overlay networking based on the desired state in the Network resource and the actual state in the calico-node DaemonSet
func isOverlaySwitch(ctx context.Context, log logr.Logger, seedClient client.Client, network *extensionsv1alpha1.Network) (bool, error) {
	desiredOverlayEnabled := true

	if network.Spec.ProviderConfig != nil && network.Spec.ProviderConfig.Raw != nil {
		networkConfig, err := calicov1alpha1helper.CalicoNetworkConfigFromNetworkResource(network)
		if err != nil {
			return false, fmt.Errorf("failed to decode network provider config: %w", err)
		}

		if networkConfig.Overlay != nil {
			desiredOverlayEnabled = networkConfig.Overlay.Enabled
		}
	}

	// Get the calico-node DaemonSet from the ManagedResource
	calicoDaemonSet, err := getDaemonSetFromManagedResource(ctx, seedClient, network.Namespace, CalicoConfigManagedResourceName, "calico-node")
	if err != nil {
		// If shoot wants overlay enabled or first reconciliation of a new cluster happens, no switch
		log.Info("Cannot read current overlay state during first reconciliation or with overlay enabled", "error", err)
		return false, nil
	}

	actualOverlayEnabled := false
	for _, container := range calicoDaemonSet.Spec.Template.Spec.Containers {
		for _, env := range container.Env {
			if env.Name == "FELIX_IPINIPENABLED" && env.Value == "true" || env.Name == "FELIX_VXLANENABLED" && env.Value == "true" {
				actualOverlayEnabled = true
			}
		}
	}

	return (desiredOverlayEnabled != actualOverlayEnabled) && !desiredOverlayEnabled, nil
}

// getDaemonSetFromManagedResource extracts a specific DaemonSet from a ManagedResource's secret
// It only decodes DaemonSet objects to avoid scheme registration issues with other resource types
func getDaemonSetFromManagedResource(ctx context.Context, c client.Client, namespace, mrName, daemonSetName string) (*appsv1.DaemonSet, error) {
	// Get the ManagedResource
	managedResource := &resourcesv1alpha1.ManagedResource{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: mrName}, managedResource); err != nil {
		return nil, fmt.Errorf("could not get ManagedResource %q: %w", mrName, err)
	}

	// Iterate through all secrets referenced by the ManagedResource
	for _, secretRef := range managedResource.Spec.SecretRefs {
		secret := &corev1.Secret{}
		if err := c.Get(ctx, client.ObjectKey{Name: secretRef.Name, Namespace: namespace}, secret); err != nil {
			return nil, fmt.Errorf("could not get secret %q: %w", secretRef.Name, err)
		}

		for _, value := range secret.Data {
			reader := yaml.NewYAMLReader(bufio.NewReader(strings.NewReader(string(value))))

			for {
				doc, err := reader.Read()
				if err != nil {
					break // End of document stream
				}

				// Decode the document to check its type
				obj, gvk, err := daemonSetDecoder.Decode(doc, nil, nil)
				if err != nil {
					continue // Skip documents that can't be decoded as DaemonSet
				}

				// Check if it's a DaemonSet with the name we're looking for
				if gvk.Kind == "DaemonSet" {
					if ds, ok := obj.(*appsv1.DaemonSet); ok && ds.Name == daemonSetName {
						return ds, nil
					}
				}
			}
		}
	}

	return nil, fmt.Errorf("DaemonSet %q not found in ManagedResource %q", daemonSetName, mrName)
}

func isMutatingAdmissionPolicyEnabled(cluster *extensionscontroller.Cluster) bool {
	if cluster.Shoot.Spec.Kubernetes.KubeAPIServer == nil {
		return false
	}

	if cluster.Shoot.Spec.Kubernetes.KubeAPIServer.FeatureGates == nil {
		return false
	}

	if enabled, ok := cluster.Shoot.Spec.Kubernetes.KubeAPIServer.FeatureGates["MutatingAdmissionPolicy"]; !ok || !enabled {
		return false
	}

	if cluster.Shoot.Spec.Kubernetes.KubeAPIServer.RuntimeConfig == nil {
		return false
	}

	rc := cluster.Shoot.Spec.Kubernetes.KubeAPIServer.RuntimeConfig
	if !rc["admissionregistration.k8s.io/v1alpha1"] && !rc["admissionregistration.k8s.io/v1beta1"] {
		return false
	}

	return true
}
