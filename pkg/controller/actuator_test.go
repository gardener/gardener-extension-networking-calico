// SPDX-FileCopyrightText: Contributors to the Gardener project
//
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	calicov1alpha1 "github.com/gardener/gardener-extension-networking-calico/pkg/apis/calico/v1alpha1"
	apisconfig "github.com/gardener/gardener-extension-networking-calico/pkg/apis/config"
)

var _ = Describe("managed resource lifecycle", func() {
	const namespace = "shoot--foo--bar"

	var (
		ctx     = context.Background()
		network = &extensionsv1alpha1.Network{ObjectMeta: metav1.ObjectMeta{Name: "calico-network", Namespace: namespace}}
		cluster = &extensionscontroller.Cluster{Shoot: &gardencorev1beta1.Shoot{}}

		newClientWithManagedResource = func() client.WithWatch {
			return fake.NewClientBuilder().WithScheme(testScheme).WithObjects(&resourcesv1alpha1.ManagedResource{
				ObjectMeta: metav1.ObjectMeta{Name: CalicoConfigManagedResourceName, Namespace: namespace},
			}).Build()
		}

		get = func(c client.Client, name string) (*resourcesv1alpha1.ManagedResource, error) {
			mr := &resourcesv1alpha1.ManagedResource{}
			err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, mr)
			return mr, err
		}
	)

	It("should delete the managed resource on Delete", func() {
		c := newClientWithManagedResource()

		Expect((&actuator{client: c, apiReader: c}).Delete(ctx, logr.Discard(), network, cluster)).To(Succeed())

		_, err := get(c, CalicoConfigManagedResourceName)
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the managed resource should be gone")
	})

	It("should delete the managed resource on ForceDelete", func() {
		c := newClientWithManagedResource()

		Expect((&actuator{client: c, apiReader: c}).ForceDelete(ctx, logr.Discard(), network, cluster)).To(Succeed())

		_, err := get(c, CalicoConfigManagedResourceName)
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the managed resource should be gone")
	})

	It("should succeed on Delete if the managed resource does not exist", func() {
		c := fake.NewClientBuilder().WithScheme(testScheme).Build()

		Expect((&actuator{client: c, apiReader: c}).Delete(ctx, logr.Discard(), network, cluster)).To(Succeed())
	})

	It("should succeed on Migrate if the managed resource does not exist", func() {
		c := fake.NewClientBuilder().WithScheme(testScheme).Build()

		Expect((&actuator{client: c, apiReader: c}).Migrate(ctx, logr.Discard(), network, cluster)).To(Succeed())
	})

	It("should keep the objects of the managed resource on Migrate", func() {
		c := newClientWithManagedResource()
		keepObjects := map[string]*bool{}

		// Record the keepObjects flag before Migrate deletes the managed resources.
		c = interceptor.NewClient(c, interceptor.Funcs{
			Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if mr, ok := obj.(*resourcesv1alpha1.ManagedResource); ok {
					current := &resourcesv1alpha1.ManagedResource{}
					if err := cl.Get(ctx, client.ObjectKeyFromObject(mr), current); err == nil {
						keepObjects[mr.Name] = current.Spec.KeepObjects
					}
				}
				return cl.Delete(ctx, obj, opts...)
			},
		})

		Expect((&actuator{client: c, apiReader: c}).Migrate(ctx, logr.Discard(), network, cluster)).To(Succeed())

		Expect(keepObjects).To(HaveKeyWithValue(CalicoConfigManagedResourceName, ptr.To(true)))
	})
})

var _ = Describe("#wantsKubeAPIServerGlobalNetworkSet", func() {
	var (
		enabled         = &calicov1alpha1.NetworkConfig{KubeAPIServerGlobalNetworkSet: &calicov1alpha1.KubeAPIServerGlobalNetworkSet{Enabled: ptr.To(true)}}
		disabled        = &calicov1alpha1.NetworkConfig{KubeAPIServerGlobalNetworkSet: &calicov1alpha1.KubeAPIServerGlobalNetworkSet{Enabled: ptr.To(false)}}
		operatorEnabled = &apisconfig.KubeAPIServerGlobalNetworkSetConfiguration{Enabled: ptr.To(true)}

		newCluster = func(hibernationEnabled, isHibernated bool) *extensionscontroller.Cluster {
			return &extensionscontroller.Cluster{Shoot: &gardencorev1beta1.Shoot{
				Spec:   gardencorev1beta1.ShootSpec{Hibernation: &gardencorev1beta1.Hibernation{Enabled: ptr.To(hibernationEnabled)}},
				Status: gardencorev1beta1.ShootStatus{IsHibernated: isHibernated},
			}}
		}

		newSelfHostedCluster = func(gardenerName string, credentialsBindingName *string, dns *gardencorev1beta1.DNS) *extensionscontroller.Cluster {
			return &extensionscontroller.Cluster{Shoot: &gardencorev1beta1.Shoot{
				Spec: gardencorev1beta1.ShootSpec{
					CredentialsBindingName: credentialsBindingName,
					DNS:                    dns,
					Provider: gardencorev1beta1.Provider{
						Workers: []gardencorev1beta1.Worker{
							{Name: "control-plane", ControlPlane: &gardencorev1beta1.WorkerControlPlane{}},
						},
					},
				},
				Status: gardencorev1beta1.ShootStatus{
					Gardener: gardencorev1beta1.Gardener{Name: gardenerName},
				},
			}}
		}
	)

	DescribeTable("should decide from the configuration, hibernation state, and self-hosted shoot state",
		func(networkConfig *calicov1alpha1.NetworkConfig, operatorConfig *apisconfig.KubeAPIServerGlobalNetworkSetConfiguration, cluster *extensionscontroller.Cluster, expected bool) {
			Expect((&actuator{kubeAPIServerGlobalNetworkSetConfig: operatorConfig}).wantsKubeAPIServerGlobalNetworkSet(cluster, networkConfig)).To(Equal(expected))
		},
		Entry("disabled", disabled, nil, newCluster(false, false), false),
		Entry("no configuration at all", nil, nil, newCluster(false, false), false),
		Entry("enabled, shoot awake", enabled, nil, newCluster(false, false), true),
		Entry("enabled, shoot without hibernation section", enabled, nil, &extensionscontroller.Cluster{Shoot: &gardencorev1beta1.Shoot{}}, true),
		// gardenlet destroys the DNSRecords before its status reports the hibernation as complete, so they cannot be
		// relied on anymore once hibernation is requested.
		Entry("enabled, shoot hibernated", enabled, nil, newCluster(true, true), false),
		Entry("enabled, shoot going into hibernation", enabled, nil, newCluster(true, false), false),
		// The DNSRecords are recreated before the network plugin is reconciled during the wake-up.
		Entry("enabled, shoot waking up", enabled, nil, newCluster(false, true), true),
		// Self-hosted shoots with managed DNS still want the GlobalNetworkSet (during gardenadm init, missing
		// DNSRecords are tolerated until the DNSRecord controller triggers reconciliation).
		Entry("explicitly enabled, self-hosted shoot bootstrapping via gardenadm with managed DNS",
			enabled, nil,
			newSelfHostedCluster("gardenadm", ptr.To("creds"), &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")}),
			true,
		),
		Entry("operator default enabled, self-hosted shoot bootstrapping via gardenadm with managed DNS",
			nil, operatorEnabled,
			newSelfHostedCluster("gardenadm", ptr.To("creds"), &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")}),
			true,
		),
		Entry("explicitly enabled, self-hosted shoot managed by gardenlet with managed DNS",
			enabled, nil,
			newSelfHostedCluster("gardenlet", ptr.To("creds"), &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")}),
			true,
		),
		Entry("explicitly disabled overrides operator default on self-hosted shoot",
			disabled, operatorEnabled,
			newSelfHostedCluster("gardenlet", ptr.To("creds"), &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")}),
			false,
		),
		// When enabled only via operator default, unmanaged-infra or DNS-less self-hosted shoots are skipped so global
		// rollout does not break shoots that never have DNSRecords.
		Entry("operator default enabled, self-hosted shoot with unmanaged infrastructure",
			nil, operatorEnabled,
			newSelfHostedCluster("gardenlet", nil, &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")}),
			false,
		),
		Entry("operator default enabled, self-hosted shoot without DNS config",
			nil, operatorEnabled,
			newSelfHostedCluster("gardenlet", ptr.To("creds"), nil),
			false,
		),
		Entry("operator default enabled, self-hosted shoot with empty DNS domain",
			nil, operatorEnabled,
			newSelfHostedCluster("gardenlet", ptr.To("creds"), &gardencorev1beta1.DNS{Domain: ptr.To("")}),
			false,
		),
		// Explicit shoot opt-in on a self-hosted shoot without managed DNS is not silently ignored.
		Entry("explicitly enabled, self-hosted shoot with unmanaged infrastructure",
			enabled, nil,
			newSelfHostedCluster("gardenlet", nil, &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")}),
			true,
		),
		Entry("explicitly enabled, self-hosted shoot without DNS config",
			enabled, nil,
			newSelfHostedCluster("gardenlet", ptr.To("creds"), nil),
			true,
		),
	)

	DescribeTable("#shouldTolerateMissingDNSRecords",
		func(cluster *extensionscontroller.Cluster, expected bool) {
			Expect(shouldTolerateMissingDNSRecords(cluster)).To(Equal(expected))
		},
		Entry("hosted shoot", newCluster(false, false), false),
		Entry("self-hosted shoot bootstrapping via gardenadm with managed DNS",
			newSelfHostedCluster("gardenadm", ptr.To("creds"), &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")}),
			true,
		),
		Entry("self-hosted shoot managed by gardenlet with managed DNS",
			newSelfHostedCluster("gardenlet", ptr.To("creds"), &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")}),
			false,
		),
		Entry("self-hosted shoot bootstrapping via gardenadm with unmanaged infrastructure",
			newSelfHostedCluster("gardenadm", nil, &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")}),
			false,
		),
		Entry("self-hosted shoot bootstrapping via gardenadm without DNS",
			newSelfHostedCluster("gardenadm", ptr.To("creds"), nil),
			false,
		),
	)
})
