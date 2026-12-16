// SPDX-FileCopyrightText: Contributors to the Gardener project
//
// SPDX-License-Identifier: Apache-2.0

package charts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	corev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	"github.com/gardener/gardener/pkg/chartrenderer"
	mockchartrenderer "github.com/gardener/gardener/pkg/chartrenderer/mock"
	"github.com/gardener/gardener/pkg/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	releaseutil "helm.sh/helm/v4/pkg/release/v1/util"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/apimachinery/pkg/version"

	"github.com/gardener/gardener-extension-networking-calico/charts"
	"github.com/gardener/gardener-extension-networking-calico/imagevector"
	calicov1alpha1 "github.com/gardener/gardener-extension-networking-calico/pkg/apis/calico/v1alpha1"
	"github.com/gardener/gardener-extension-networking-calico/pkg/calico"
)

var (
	trueVar    = true
	mtuVar     = "1430"
	defaultMtu = "0"
)

var _ = Describe("Chart package test", func() {
	var (
		kubernetesVersion                                          = "1.33.0"
		podCIDR                                                    = calicov1alpha1.CIDR("12.0.0.0/8")
		nodeCIDR                                                   = "10.250.0.0/8"
		usePodCidr                                                 = calicov1alpha1.CIDR("usePodCidr")
		crossSubnet                                                = calicov1alpha1.CrossSubnet
		always                                                     = calicov1alpha1.Always
		never                                                      = calicov1alpha1.Never
		invalid                            calicov1alpha1.PoolMode = "invalid"
		autodetectionMethod                                        = "interface=eth1"
		backendNone                                                = calicov1alpha1.None
		backendVXLan                                               = calicov1alpha1.VXLan
		backendBird                                                = calicov1alpha1.Bird
		backendInvalid                                             = calicov1alpha1.Backend("invalid")
		poolIPIP                                                   = calicov1alpha1.PoolIPIP
		poolVXlan                                                  = calicov1alpha1.PoolVXLan
		felixServiceLoopPreventionDisabled                         = calicov1alpha1.ServiceLoopPreventionDisabled

		network                          *extensionsv1alpha1.Network
		networkConfigNil                 *calicov1alpha1.NetworkConfig
		networkConfigNilValues           *calicov1alpha1.NetworkConfig
		networkConfigBackendNone         *calicov1alpha1.NetworkConfig
		networkConfigAll                 *calicov1alpha1.NetworkConfig
		networkConfigAllFelix            *calicov1alpha1.NetworkConfig
		networkConfigAllMTU              *calicov1alpha1.NetworkConfig
		networkConfigAllEBPFDataplane    *calicov1alpha1.NetworkConfig
		networkConfigDeprecated          *calicov1alpha1.NetworkConfig
		networkConfigInvalid             *calicov1alpha1.NetworkConfig
		networkConfigOverlayDisabled     *calicov1alpha1.NetworkConfig
		networkConfigOverlayDisabledBird *calicov1alpha1.NetworkConfig
		networkConfigWireguard           *calicov1alpha1.NetworkConfig
		networkConfigBirdExporter        *calicov1alpha1.NetworkConfig
		networkConfigMultus              *calicov1alpha1.NetworkConfig
		networkConfigVPATyphaDisabled    *calicov1alpha1.NetworkConfig

		networkConfigNilFunc                 = func() *calicov1alpha1.NetworkConfig { return networkConfigNil }
		networkConfigNilValuesFunc           = func() *calicov1alpha1.NetworkConfig { return networkConfigNilValues }
		networkConfigBackendNoneFunc         = func() *calicov1alpha1.NetworkConfig { return networkConfigBackendNone }
		networkConfigAllFunc                 = func() *calicov1alpha1.NetworkConfig { return networkConfigAll }
		networkConfigAllMTUFunc              = func() *calicov1alpha1.NetworkConfig { return networkConfigAllMTU }
		networkConfigAllFelixFunc            = func() *calicov1alpha1.NetworkConfig { return networkConfigAllFelix }
		networkConfigAllEBPFDataplaneFunc    = func() *calicov1alpha1.NetworkConfig { return networkConfigAllEBPFDataplane }
		networkConfigDeprecatedFunc          = func() *calicov1alpha1.NetworkConfig { return networkConfigDeprecated }
		networkConfigOverlayDisabledFunc     = func() *calicov1alpha1.NetworkConfig { return networkConfigOverlayDisabled }
		networkConfigOverlayDisabledBirdFunc = func() *calicov1alpha1.NetworkConfig { return networkConfigOverlayDisabledBird }
		networkConfigWireguardFunc           = func() *calicov1alpha1.NetworkConfig { return networkConfigWireguard }
		networkConfigBirdExporterFunc        = func() *calicov1alpha1.NetworkConfig { return networkConfigBirdExporter }
		networkConfigMultusFunc              = func() *calicov1alpha1.NetworkConfig { return networkConfigMultus }
		networkConfigVPATyphaDisabledFunc    = func() *calicov1alpha1.NetworkConfig { return networkConfigVPATyphaDisabled }

		objectMeta = metav1.ObjectMeta{
			Name:      "foo",
			Namespace: "bar",
		}
	)

	BeforeEach(func() {
		network = &extensionsv1alpha1.Network{
			ObjectMeta: objectMeta,
			Spec: extensionsv1alpha1.NetworkSpec{
				ServiceCIDR: "10.0.0.0/8",
				PodCIDR:     string(podCIDR),
				IPFamilies:  []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4},
			},
		}
		networkConfigNil = nil
		networkConfigNilValues = &calicov1alpha1.NetworkConfig{
			Backend: &backendBird,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &usePodCidr,
				Type: "host-local",
			},
		}
		networkConfigBackendNone = &calicov1alpha1.NetworkConfig{
			Backend: &backendNone,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
		}
		networkConfigAll = &calicov1alpha1.NetworkConfig{
			Backend: &backendVXLan,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			IPv4: &calicov1alpha1.IPv4{
				Pool:                &poolVXlan,
				Mode:                &crossSubnet,
				AutoDetectionMethod: &autodetectionMethod,
			},
		}
		networkConfigAllFelix = &calicov1alpha1.NetworkConfig{
			Backend: &backendVXLan,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			IPv4: &calicov1alpha1.IPv4{
				Pool:                &poolVXlan,
				Mode:                &crossSubnet,
				AutoDetectionMethod: &autodetectionMethod,
			},
			ServiceLoopPrevention: &felixServiceLoopPreventionDisabled,
		}
		networkConfigAllMTU = &calicov1alpha1.NetworkConfig{
			Backend: &backendVXLan,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			IPv4: &calicov1alpha1.IPv4{
				Pool:                &poolVXlan,
				Mode:                &crossSubnet,
				AutoDetectionMethod: &autodetectionMethod,
			},
			VethMTU: &mtuVar,
		}
		networkConfigAllEBPFDataplane = &calicov1alpha1.NetworkConfig{
			Backend: &backendVXLan,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			IPv4: &calicov1alpha1.IPv4{
				Pool:                &poolVXlan,
				Mode:                &crossSubnet,
				AutoDetectionMethod: &autodetectionMethod,
			},
			EbpfDataplane: &calicov1alpha1.EbpfDataplane{
				Enabled: true,
			},
		}
		networkConfigDeprecated = &calicov1alpha1.NetworkConfig{
			Backend: &backendBird,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			IPIP:                  &crossSubnet,
			IPAutoDetectionMethod: &autodetectionMethod,
		}
		networkConfigInvalid = &calicov1alpha1.NetworkConfig{
			Backend: &backendInvalid,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			IPv4: &calicov1alpha1.IPv4{
				Mode:                &invalid,
				AutoDetectionMethod: &autodetectionMethod,
			},
		}
		networkConfigOverlayDisabled = &calicov1alpha1.NetworkConfig{
			Overlay: &calicov1alpha1.Overlay{Enabled: false},
			Backend: &backendNone,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			IPv4: &calicov1alpha1.IPv4{
				Mode:                &never,
				AutoDetectionMethod: &autodetectionMethod,
			},
			IPAutoDetectionMethod: &autodetectionMethod,
		}
		// overlay disabled with bird backend and no explicit IPv4 config — the real-world case
		// where Felix must not create a tunl0 device
		networkConfigOverlayDisabledBird = &calicov1alpha1.NetworkConfig{
			Overlay: &calicov1alpha1.Overlay{Enabled: false},
			Backend: &backendBird,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
		}
		networkConfigVPATyphaDisabled = &calicov1alpha1.NetworkConfig{
			Backend: &backendBird,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			Typha: &calicov1alpha1.Typha{
				Enabled: false,
			},
			AutoScaling: &calicov1alpha1.AutoScaling{
				Mode: calicov1alpha1.AutoscalingModeVPA,
			},
		}
		networkConfigWireguard = &calicov1alpha1.NetworkConfig{
			Backend: &backendBird,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			WireguardEncryption: true,
		}
		networkConfigBirdExporter = &calicov1alpha1.NetworkConfig{
			Backend: &backendBird,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			BirdExporter: &calicov1alpha1.BirdExporter{
				Enabled: true,
			},
		}
		networkConfigMultus = &calicov1alpha1.NetworkConfig{
			Backend: &backendBird,
			IPAM: &calicov1alpha1.IPAM{
				CIDR: &podCIDR,
				Type: "host-local",
			},
			Multus: &calicov1alpha1.Multus{
				Enabled:           true,
				InstallCNIPlugins: &trueVar,
			},
		}
	})

	DescribeTable("#ComputeCalicoChartValues",
		func(config func() *calicov1alpha1.NetworkConfig, configResult func() *calicov1alpha1.NetworkConfig, typhaEnabled bool, wantsVPA bool,
			kubeProxyEnabled bool, mtu string, ipinip bool, bpf bool, kubeProxyMode *corev1beta1.ProxyMode, pool string, birdExporterEnabled bool, multusEnabled bool, installCNIPlugins bool,
			modeFunc func() string, detectionMethodFunc func() *string, nodesFunc func() *string, additionalGlobalOptions map[string]string) {
			values, err := ComputeCalicoChartValues(network, config(), kubernetesVersion, wantsVPA, kubeProxyEnabled, kubeProxyMode, false, nodesFunc(), []string{network.Spec.PodCIDR}, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4}, nil)
			Expect(err).To(BeNil())

			expected := map[string]interface{}{
				"images": map[string]interface{}{
					"calico":                         imagevector.CalicoImage(kubernetesVersion),
					"calico-third-party-cni-plugins": imagevector.CalicoThirdPartyCNIPluginsImage(kubernetesVersion),
					"calico-node":                    imagevector.CalicoNodeImage(kubernetesVersion),
					"calico-cpa":                     imagevector.ClusterProportionalAutoscalerImage(kubernetesVersion),
					"calico-cpva":                    imagevector.ClusterProportionalVerticalAutoscalerImage(kubernetesVersion),
					"bird-exporter":                  imagevector.BirdExporterImage(kubernetesVersion),
					"multus-cni":                     imagevector.MultusImage(kubernetesVersion),
					"cni-plugins":                    imagevector.CNIPluginsImage(kubernetesVersion),
				},
				"global": map[string]string{
					"podCIDR": network.Spec.PodCIDR,
				},
				"autoscaling": map[string]interface{}{
					"kubeControllers": wantsVPA,
				},
				"config": map[string]interface{}{
					"backend": string(*configResult().Backend),
					"ipam": map[string]interface{}{
						"assign_ipv4": true,
						"assign_ipv6": false,
						"type":        configResult().IPAM.Type,
						"subnet":      string(*configResult().IPAM.CIDR),
						"ranges":      nil,
					},
					"typha": map[string]interface{}{
						"enabled": typhaEnabled,
					},
					"kubeControllers": map[string]interface{}{
						"enabled": configResult().Backend != &backendNone,
					},
					"veth_mtu": mtu,
					"monitoring": map[string]interface{}{
						"enabled":          true,
						"typhaMetricsPort": "9093",
						"felixMetricsPort": "9091",
						"birdMetricsPort":  "9094",
					},
					"nonPrivileged": false,
					"felix": map[string]interface{}{
						"ipinip": map[string]interface{}{
							"enabled": ipinip,
						},
						"bpf": map[string]interface{}{
							"enabled": bpf,
						},
						"bpfKubeProxyIPTablesCleanup": map[string]interface{}{
							"enabled": !kubeProxyEnabled,
						},
						"nftables": map[string]interface{}{
							"enabled": kubeProxyMode != nil && *kubeProxyMode == corev1beta1.ProxyModeNFTables,
						},
					},
					"ipv4": map[string]interface{}{
						"enabled":             true,
						"pool":                pool,
						"mode":                modeFunc(),
						"autoDetectionMethod": nil,
						"wireguard":           configResult().WireguardEncryption,
					},
					"ipv6": map[string]interface{}{
						"enabled":             false,
						"pool":                "",
						"mode":                "",
						"autoDetectionMethod": nil,
						"natOutgoing":         configResult().WireguardEncryption,
						"wireguard":           configResult().WireguardEncryption,
					},
					"birdExporter": map[string]interface{}{
						"enabled": birdExporterEnabled,
					},
					"multus": map[string]interface{}{
						"enabled":           multusEnabled,
						"installCNIPlugins": installCNIPlugins,
					},
					"calicoNode": map[string]interface{}{},
				},
			}
			if config != nil && config() != nil {
				if config().ServiceLoopPrevention != nil {
					expected["config"].(map[string]interface{})["felix"].(map[string]interface{})["serviceLoopPrevention"] = string(*config().ServiceLoopPrevention)
				}
				if config().AutoScaling != nil && config().AutoScaling.Mode == calicov1alpha1.AutoscalingModeVPA {
					if typhaEnabled {
						expected["autoscaling"].(map[string]interface{})["typha"] = strconv.FormatBool(true)
					}
					expected["autoscaling"].(map[string]interface{})["node"] = strconv.FormatBool(true)
					expected["autoscaling"].(map[string]interface{})["resourceRequests"] = calculateResourceRequests(config().AutoScaling.Resources)
				}
			}
			if detectionMethodFunc() != nil {
				expected["config"].(map[string]interface{})["ipv4"].(map[string]interface{})["autoDetectionMethod"] = *detectionMethodFunc()
			}
			for k, v := range additionalGlobalOptions {
				expected["global"].(map[string]string)[k] = v
			}
			Expect(values).To(Equal(expected))
		},

		Entry("empty network config should properly render calico chart values",
			networkConfigNilFunc, networkConfigNilValuesFunc,
			true, false, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, false, false,
			func() string { return string(always) }, func() *string { return nil },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("empty network config should properly render calico chart values even without node cidr",
			networkConfigNilFunc, networkConfigNilValuesFunc,
			true, false, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, false, false,
			func() string { return string(always) }, func() *string { return nil },
			func() *string { return nil }, nil),
		Entry("should disable felix ip in ip and set pool mode to never when setting backend to none",
			networkConfigBackendNoneFunc, networkConfigBackendNoneFunc,
			true, false, true, defaultMtu, false, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, false, false,
			func() string { return string(never) }, func() *string { return nil },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should correctly compute all of the calico chart values",
			networkConfigAllFunc, networkConfigAllFunc,
			true, true, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolVXlan), false, false, false,
			func() string { return string(*networkConfigAll.IPv4.Mode) }, func() *string { return networkConfigAll.IPv4.AutoDetectionMethod },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should correctly compute all of the calico chart values with mtu",
			networkConfigAllMTUFunc, networkConfigAllMTUFunc,
			true, false, true, mtuVar, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolVXlan), false, false, false,
			func() string { return string(*networkConfigAll.IPv4.Mode) }, func() *string { return networkConfigAll.IPv4.AutoDetectionMethod },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should correctly compute all of the calico chart values with serviceLoopPrevention",
			networkConfigAllFelixFunc, networkConfigAllFelixFunc,
			true, true, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolVXlan), false, false, false,
			func() string { return string(*networkConfigAll.IPv4.Mode) }, func() *string { return networkConfigAll.IPv4.AutoDetectionMethod },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should correctly compute all of the calico chart values with ebpf dataplane enabled and kube-proxy disabled",
			networkConfigAllEBPFDataplaneFunc, networkConfigAllEBPFDataplaneFunc,
			true, false, false, defaultMtu, true, true, nil, string(poolVXlan), false, false, false,
			func() string { return string(*networkConfigAll.IPv4.Mode) }, func() *string { return networkConfigAll.IPv4.AutoDetectionMethod },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should correctly compute all of the calico chart values with overlay disabled",
			networkConfigOverlayDisabledFunc, networkConfigOverlayDisabledFunc,
			true, true, true, defaultMtu, false, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, false, false,
			func() string { return string(*networkConfigOverlayDisabled.IPv4.Mode) }, func() *string { return networkConfigOverlayDisabled.IPv4.AutoDetectionMethod },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR, "overlayEnabled": "false", "snatToUpstreamDNSEnabled": "true"}),
		Entry("should correctly compute all of the calico chart values with overlay disabled, but no node cidr",
			networkConfigOverlayDisabledFunc, networkConfigOverlayDisabledFunc,
			true, true, true, defaultMtu, false, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, false, false,
			func() string { return string(*networkConfigOverlayDisabled.IPv4.Mode) }, func() *string { return networkConfigOverlayDisabled.IPv4.AutoDetectionMethod },
			func() *string { return nil }, map[string]string{"overlayEnabled": "false", "snatToUpstreamDNSEnabled": "true"}),
		Entry("should disable felix ip in ip when overlay is disabled with bird backend and no explicit IPv4 config",
			networkConfigOverlayDisabledBirdFunc, networkConfigOverlayDisabledBirdFunc,
			true, true, true, defaultMtu, false, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, false, false,
			func() string { return string(never) }, func() *string { return nil },
			func() *string { return nil }, map[string]string{"overlayEnabled": "false", "snatToUpstreamDNSEnabled": "true"}),
		Entry("should respect deprecated fields in order to keep backwards compatibility",
			networkConfigDeprecatedFunc, networkConfigDeprecatedFunc,
			true, true, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, false, false,
			func() string { return string(*networkConfigDeprecated.IPIP) }, func() *string { return networkConfigDeprecated.IPAutoDetectionMethod },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should correctly compute all of the calico chart values with wireguard enabled",
			networkConfigWireguardFunc, networkConfigWireguardFunc,
			true, false, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, false, false,
			func() string { return string(always) }, func() *string { return nil },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should correctly compute all of the calico chart values with bird-exporter enabled",
			networkConfigBirdExporterFunc, networkConfigBirdExporterFunc,
			true, false, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), true, false, false,
			func() string { return string(always) }, func() *string { return nil },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should correctly compute all of the calico chart values with multus enabled",
			networkConfigMultusFunc, networkConfigMultusFunc,
			true, false, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, true, true,
			func() string { return string(always) }, func() *string { return nil },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should not create VPA config for typha when typha is disabled",
			networkConfigVPATyphaDisabledFunc, networkConfigVPATyphaDisabledFunc,
			false, true, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeIPTables), string(poolIPIP), false, false, false,
			func() string { return string(always) }, func() *string { return nil },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
		Entry("should set nftables to enabled if kube-proxy mode is nftables",
			networkConfigNilFunc, networkConfigNilValuesFunc,
			true, false, true, defaultMtu, true, false, pointer(corev1beta1.ProxyModeNFTables), string(poolIPIP), false, false, false,
			func() string { return string(always) }, func() *string { return nil },
			func() *string { return &nodeCIDR }, map[string]string{"nodeCIDR": nodeCIDR}),
	)

	Describe("#ComputeCalicoChartValues", func() {
		var podCIDR = "12.0.0.0/8"
		DescribeTable("should correctly compute calico chart values with non-privileged mode enabled",
			func(config func() *calicov1alpha1.NetworkConfig, expectedResult bool) {
				values, err := ComputeCalicoChartValues(network, config(), kubernetesVersion, true, true, nil, true, &nodeCIDR, nil, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4}, nil)
				Expect(err).To(BeNil())

				actual, err := utils.GetFromValuesMap(values, "config", "nonPrivileged")
				Expect(err).To(BeNil())
				Expect(actual).To(Equal(expectedResult))
			},

			Entry("default", networkConfigAllFunc, true),
			Entry("ebpf dataplane enabled", networkConfigAllEBPFDataplaneFunc, false),
		)

		It("should error on invalid config value", func() {
			_, err := ComputeCalicoChartValues(network, networkConfigInvalid, kubernetesVersion, true, true, nil, false, &nodeCIDR, nil, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4}, nil)
			Expect(err).To(Equal(fmt.Errorf("error when generating calico config: unsupported value for backend: invalid")))
		})

		Context("IPv4", func() {
			BeforeEach(func() {
				network = &extensionsv1alpha1.Network{
					Spec: extensionsv1alpha1.NetworkSpec{
						IPFamilies: []extensionsv1alpha1.IPFamily{
							extensionsv1alpha1.IPFamilyIPv4,
						},
						PodCIDR: podCIDR,
					},
				}
			})
			It("should correctly configure for IPv4 networks", func() {
				values, err := ComputeCalicoChartValues(
					network,
					nil, "", false, false, nil, false, nil, nil, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4},
					nil,
				)
				Expect(err).NotTo(HaveOccurred())

				Expect(values["config"]).To(And(
					HaveKeyWithValue("ipam", Equal(map[string]interface{}{
						"type":        "host-local",
						"subnet":      "usePodCidr",
						"assign_ipv4": true,
						"assign_ipv6": false,
						"ranges":      nil,
					})),
					HaveKeyWithValue("ipv4", Equal(map[string]interface{}{
						"enabled":             true,
						"pool":                "ipip",
						"mode":                "Always",
						"autoDetectionMethod": nil,
						"wireguard":           false,
					})),
					HaveKeyWithValue("ipv6",
						HaveKeyWithValue("enabled", false),
					),
				))
				Expect(values["global"]).To(
					HaveKeyWithValue("podCIDR", podCIDR),
				)
			})
			It("should use overrides from the config", func() {
				config := &calicov1alpha1.NetworkConfig{
					IPv4: &calicov1alpha1.IPv4{
						Pool:                pointer(calicov1alpha1.PoolVXLan),
						Mode:                pointer(calicov1alpha1.CrossSubnet),
						AutoDetectionMethod: pointer("first-found"),
					},
				}
				values, err := ComputeCalicoChartValues(
					network, config,
					"", false, false, nil, false, nil, nil, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4},
					nil,
				)
				Expect(err).NotTo(HaveOccurred())

				Expect(values["config"]).To(And(
					HaveKeyWithValue("ipam", Equal(map[string]interface{}{
						"type":        "host-local",
						"subnet":      "usePodCidr",
						"assign_ipv4": true,
						"assign_ipv6": false,
						"ranges":      nil,
					})),
					HaveKeyWithValue("ipv4", Equal(map[string]interface{}{
						"enabled":             true,
						"pool":                "vxlan",
						"mode":                "CrossSubnet",
						"autoDetectionMethod": "first-found",
						"wireguard":           false,
					})),
					HaveKeyWithValue("ipv6",
						HaveKeyWithValue("enabled", false),
					),
				))
				Expect(values["global"]).To(
					HaveKeyWithValue("podCIDR", podCIDR),
				)
			})
			It("should use (deprecated) IPIP overrides", func() {
				config := &calicov1alpha1.NetworkConfig{
					IPIP: pointer(calicov1alpha1.Off),
				}
				values, err := ComputeCalicoChartValues(
					network, config,
					"", false, false, nil, false, nil, nil, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4},
					nil,
				)
				Expect(err).NotTo(HaveOccurred())

				Expect(values["config"]).To(And(
					HaveKeyWithValue("ipam", Equal(map[string]interface{}{
						"type":        "host-local",
						"subnet":      "usePodCidr",
						"assign_ipv4": true,
						"assign_ipv6": false,
						"ranges":      nil,
					})),
					HaveKeyWithValue("ipv4", Equal(map[string]interface{}{
						"enabled":             true,
						"pool":                "ipip",
						"mode":                "Off",
						"autoDetectionMethod": nil,
						"wireguard":           false,
					})),
					HaveKeyWithValue("ipv6",
						HaveKeyWithValue("enabled", false),
					),
				))
				Expect(values["global"]).To(
					HaveKeyWithValue("podCIDR", podCIDR),
				)
			})
		})
		Context("IPv6", func() {
			BeforeEach(func() {
				network = &extensionsv1alpha1.Network{
					Spec: extensionsv1alpha1.NetworkSpec{
						IPFamilies: []extensionsv1alpha1.IPFamily{
							extensionsv1alpha1.IPFamilyIPv6,
						},
					},
				}
			})
			It("should correctly configure for IPv6 networks", func() {
				values, err := ComputeCalicoChartValues(
					network,
					nil, "", false, false, nil, false, nil, []string{"2001:0db8:85a3:0000::/56"}, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv6},
					nil,
				)
				Expect(err).NotTo(HaveOccurred())

				Expect(values["config"]).To(And(
					HaveKeyWithValue("ipam", Equal(map[string]interface{}{
						"type":        "host-local",
						"subnet":      "usePodCidrIPv6",
						"assign_ipv4": false,
						"assign_ipv6": true,
						"ranges":      nil,
					})),
					HaveKeyWithValue("ipv4",
						HaveKeyWithValue("enabled", false),
					),
					HaveKeyWithValue("ipv6", Equal(map[string]interface{}{
						"enabled":             true,
						"pool":                "vxlan",
						"mode":                "Never",
						"autoDetectionMethod": nil,
						"natOutgoing":         false,
						"wireguard":           false,
					})),
				))
				Expect(values["global"]).To(
					HaveKeyWithValue("podCIDRv6", "2001:0db8:85a3:0000::/56"),
				)
			})
			It("should use overrides from the config", func() {
				config := &calicov1alpha1.NetworkConfig{
					IPv6: &calicov1alpha1.IPv6{
						Pool:                pointer(calicov1alpha1.PoolVXLan),
						Mode:                pointer(calicov1alpha1.CrossSubnet),
						AutoDetectionMethod: pointer("first-found"),
					},
				}
				values, err := ComputeCalicoChartValues(
					network, config,
					"", false, false, nil, false, nil, []string{"2001:0db8:85a3:0000::/56"}, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv6},
					nil,
				)
				Expect(err).NotTo(HaveOccurred())

				Expect(values["config"]).To(And(
					HaveKeyWithValue("ipam", Equal(map[string]interface{}{
						"type":        "host-local",
						"subnet":      "usePodCidrIPv6",
						"assign_ipv4": false,
						"assign_ipv6": true,
						"ranges":      nil,
					})),
					HaveKeyWithValue("ipv4",
						HaveKeyWithValue("enabled", false),
					),
					HaveKeyWithValue("ipv6", Equal(map[string]interface{}{
						"enabled":             true,
						"pool":                "vxlan",
						"mode":                "CrossSubnet",
						"autoDetectionMethod": "first-found",
						"natOutgoing":         false,
						"wireguard":           false,
					})),
				))
				Expect(values["global"]).To(
					HaveKeyWithValue("podCIDRv6", "2001:0db8:85a3:0000::/56"),
				)
			})
		})
		Context("Dual-stack", func() {
			BeforeEach(func() {
				network = &extensionsv1alpha1.Network{
					Spec: extensionsv1alpha1.NetworkSpec{
						IPFamilies: []extensionsv1alpha1.IPFamily{
							extensionsv1alpha1.IPFamilyIPv6,
							extensionsv1alpha1.IPFamilyIPv4,
						},
						PodCIDR: podCIDR,
					},
				}
			})
			It("should correctly configure for Dual-stack networks", func() {
				values, err := ComputeCalicoChartValues(
					network,
					nil, "", false, false, nil, false, nil, []string{"2001:0db8:85a3:0000::/56", podCIDR}, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4, extensionsv1alpha1.IPFamilyIPv6},
					nil,
				)
				Expect(err).NotTo(HaveOccurred())

				Expect(values["config"]).To(And(
					HaveKeyWithValue("ipam", Equal(map[string]interface{}{
						"type":        "host-local",
						"subnet":      "",
						"assign_ipv4": true,
						"assign_ipv6": true,
						"ranges":      []interface{}{[]interface{}{map[string]interface{}{"subnet": "usePodCidrIPv6"}}, []interface{}{map[string]interface{}{"subnet": "usePodCidr"}}},
					})),
					HaveKeyWithValue("ipv4",
						HaveKeyWithValue("enabled", true),
					),
					HaveKeyWithValue("ipv6", Equal(map[string]interface{}{
						"enabled":             true,
						"pool":                "vxlan",
						"mode":                "Never",
						"autoDetectionMethod": nil,
						"natOutgoing":         false,
						"wireguard":           false,
					})),
				))
				Expect(values["global"]).To(And(
					HaveKeyWithValue("podCIDR", podCIDR),
					HaveKeyWithValue("podCIDRv6", "2001:0db8:85a3:0000::/56"),
				))
			})
		})
		Context("nftables", func() {
			BeforeEach(func() {
				network = &extensionsv1alpha1.Network{}
			})
			It("should not enable nftables if kube-proxy is in iptables mode", func() {
				enablekubeproxy := true
				kubeproxymode := corev1beta1.ProxyModeIPTables
				values, err := ComputeCalicoChartValues(network, nil, kubernetesVersion, false, enablekubeproxy, &kubeproxymode, false, nil, nil, nil, nil)
				Expect(err).NotTo(HaveOccurred())

				Expect(values["config"]).To(
					HaveKeyWithValue("felix", And(
						HaveKeyWithValue("bpf", HaveKeyWithValue("enabled", false)),
						HaveKeyWithValue("bpfKubeProxyIPTablesCleanup", HaveKeyWithValue("enabled", false)),
						HaveKeyWithValue("nftables", HaveKeyWithValue("enabled", false)),
					)),
				)
			})

			It("should not enable nftables if kube-proxy is in ipvs mode", func() {
				enablekubeproxy := true
				kubeproxymode := corev1beta1.ProxyModeIPVS
				values, err := ComputeCalicoChartValues(network, nil, kubernetesVersion, false, enablekubeproxy, &kubeproxymode, false, nil, nil, nil, nil)
				Expect(err).NotTo(HaveOccurred())

				Expect(values["config"]).To(
					HaveKeyWithValue("felix", And(
						HaveKeyWithValue("bpf", HaveKeyWithValue("enabled", false)),
						HaveKeyWithValue("bpfKubeProxyIPTablesCleanup", HaveKeyWithValue("enabled", false)),
						HaveKeyWithValue("nftables", HaveKeyWithValue("enabled", false)),
					)),
				)
			})

			It("should enable nftables if kube-proxy is in nftables mode", func() {
				enablekubeproxy := true
				kubeproxymode := corev1beta1.ProxyModeNFTables
				values, err := ComputeCalicoChartValues(network, nil, kubernetesVersion, false, enablekubeproxy, &kubeproxymode, false, nil, nil, nil, nil)
				Expect(err).NotTo(HaveOccurred())

				Expect(values["config"]).To(
					HaveKeyWithValue("felix", And(
						HaveKeyWithValue("bpf", HaveKeyWithValue("enabled", false)),
						HaveKeyWithValue("bpfKubeProxyIPTablesCleanup", HaveKeyWithValue("enabled", false)),
						HaveKeyWithValue("nftables", HaveKeyWithValue("enabled", true)),
					)),
				)
			})
		})
	})

	Describe("#RenderCalicoChart", func() {
		var (
			ctrl                *gomock.Controller
			mockChartRenderer   *mockchartrenderer.MockInterface
			testManifestContent string
			mkManifest          func(name string) releaseutil.Manifest
		)
		BeforeEach(func() {
			ctrl = gomock.NewController(GinkgoT())
			mockChartRenderer = mockchartrenderer.NewMockInterface(ctrl)
			testManifestContent = "test-content"
			mkManifest = func(name string) releaseutil.Manifest {
				return releaseutil.Manifest{Name: fmt.Sprintf("test/templates/%s", name), Content: testManifestContent}
			}
		})

		Describe("gardener-kube-apiserver GlobalNetworkSet", func() {
			renderChart := func(kubeAPIServerCIDRs []string) string {
				renderer := chartrenderer.NewWithServerVersion(&version.Info{GitVersion: kubernetesVersion})

				manifest, err := RenderCalicoChart(renderer, network, networkConfigNil, kubernetesVersion, false, true,
					nil, false, nil, nil, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4}, kubeAPIServerCIDRs)
				Expect(err).NotTo(HaveOccurred())

				return string(manifest)
			}

			It("should not render it if no CIDRs are given", func() {
				manifest := renderChart(nil)

				// The CRD is always part of the chart, the object is not.
				Expect(manifest).To(ContainSubstring("globalnetworksets.crd.projectcalico.org"))
				Expect(manifest).NotTo(ContainSubstring("name: gardener-kube-apiserver"))
			})

			It("should render it next to the CRD it needs", func() {
				manifest := renderChart([]string{"192.0.2.34/32", "2001:db8::1/128"})

				Expect(manifest).To(ContainSubstring("globalnetworksets.crd.projectcalico.org"))
				Expect(manifest).To(ContainSubstring(`apiVersion: crd.projectcalico.org/v1
kind: GlobalNetworkSet
metadata:
  name: gardener-kube-apiserver
  labels:
    networking.gardener.cloud/endpoint: kube-apiserver
spec:
  nets:
  - 192.0.2.34/32
  - 2001:db8::1/128`))
			})
		})

		Describe("CNI network configuration", func() {
			It("should render a valid network configuration list with CNI spec version 1.0.0", func() {
				renderer := chartrenderer.NewWithServerVersion(&version.Info{GitVersion: kubernetesVersion})

				manifest, err := RenderCalicoChart(renderer, network, networkConfigNil, kubernetesVersion, false, true,
					nil, false, nil, nil, []extensionsv1alpha1.IPFamily{extensionsv1alpha1.IPFamilyIPv4}, nil)
				Expect(err).NotTo(HaveOccurred())

				var cniNetworkConfig string
				decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(manifest), 4096)
				for {
					configMap := &corev1.ConfigMap{}
					if err := decoder.Decode(configMap); err != nil {
						if errors.Is(err, io.EOF) {
							break
						}
						Expect(err).NotTo(HaveOccurred())
					}
					if configMap.Kind == "ConfigMap" && configMap.Name == "calico-config" {
						cniNetworkConfig = configMap.Data["cni_network_config"]
						break
					}
				}
				Expect(cniNetworkConfig).NotTo(BeEmpty())

				// The MTU placeholder is replaced by the calico install-cni container on the node.
				cniNetworkConfig = strings.ReplaceAll(cniNetworkConfig, "__CNI_MTU__", "1440")

				var conflist struct {
					Name       string `json:"name"`
					CNIVersion string `json:"cniVersion"`
					Plugins    []struct {
						Type string `json:"type"`
					} `json:"plugins"`
				}
				Expect(json.Unmarshal([]byte(cniNetworkConfig), &conflist)).To(Succeed())
				Expect(conflist.Name).To(Equal("k8s-pod-network"))
				Expect(conflist.CNIVersion).To(Equal("1.0.0"))
				Expect(conflist.Plugins).To(HaveLen(2))
				Expect(conflist.Plugins[0].Type).To(Equal("calico"))
				Expect(conflist.Plugins[1].Type).To(Equal("portmap"))
			})
		})

		DescribeTable("Render Calico charts correctly",
			func(nodes *string) {
				mockChartRenderer.EXPECT().RenderEmbeddedFS(charts.InternalChart, calico.CalicoChartPath, calico.ReleaseName, metav1.NamespaceSystem, gomock.Any()).Return(&chartrenderer.RenderedChart{
					ChartName: "test",
					Manifests: []releaseutil.Manifest{
						mkManifest(CalicoConfigKey),
					},
				}, nil)

				_, err := RenderCalicoChart(mockChartRenderer, network, networkConfigNil, kubernetesVersion, false, true, nil, false, nodes, nil, nil, nil)
				Expect(err).NotTo(HaveOccurred())

			},

			Entry("with node cidr", &nodeCIDR),
			Entry("without node cidr", nil),
		)
	})
})

func pointer[T any](v T) *T {
	return &v
}
