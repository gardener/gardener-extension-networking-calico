// SPDX-FileCopyrightText: Contributors to the Gardener project
//
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"

	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	calicov1alpha1 "github.com/gardener/gardener-extension-networking-calico/pkg/apis/calico/v1alpha1"
	apisconfig "github.com/gardener/gardener-extension-networking-calico/pkg/apis/config"
	"github.com/gardener/gardener-extension-networking-calico/pkg/calico"
)

var _ = Describe("DNSRecord controller", func() {
	const namespace = "kube-system"

	var (
		ctx = context.Background()

		newDNSRecord = func(role string, recordType extensionsv1alpha1.DNSRecordType, values ...string) *extensionsv1alpha1.DNSRecord {
			return &extensionsv1alpha1.DNSRecord{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "shoot-" + role,
					Namespace: namespace,
					Labels: map[string]string{
						v1beta1constants.GardenRole: v1beta1constants.GardenRoleControlPlane,
						v1beta1constants.LabelRole:  role,
					},
				},
				Spec: extensionsv1alpha1.DNSRecordSpec{
					RecordType: recordType,
					Values:     values,
				},
			}
		}

		newClusterObject = func(shoot *gardencorev1beta1.Shoot) *extensionsv1alpha1.Cluster {
			rawShoot, err := json.Marshal(shoot)
			Expect(err).NotTo(HaveOccurred())
			return &extensionsv1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: namespace},
				Spec: extensionsv1alpha1.ClusterSpec{
					Shoot: runtime.RawExtension{Raw: rawShoot},
				},
			}
		}

		selfHostedShoot = func() *gardencorev1beta1.Shoot {
			return &gardencorev1beta1.Shoot{
				Spec: gardencorev1beta1.ShootSpec{
					CredentialsBindingName: ptr.To("creds"),
					DNS:                    &gardencorev1beta1.DNS{Domain: ptr.To("shoot.example.com")},
					Provider: gardencorev1beta1.Provider{
						Workers: []gardencorev1beta1.Worker{
							{Name: "control-plane", ControlPlane: &gardencorev1beta1.WorkerControlPlane{}},
						},
					},
				},
				Status: gardencorev1beta1.ShootStatus{
					Gardener: gardencorev1beta1.Gardener{Name: "gardenadm"},
				},
			}
		}

		newNetwork = func(networkConfig *calicov1alpha1.NetworkConfig, lastOp *gardencorev1beta1.LastOperation) *extensionsv1alpha1.Network {
			var providerConfig *runtime.RawExtension
			if networkConfig != nil {
				networkConfig.TypeMeta = metav1.TypeMeta{
					APIVersion: calicov1alpha1.SchemeGroupVersion.String(),
					Kind:       "NetworkConfig",
				}
				raw, err := json.Marshal(networkConfig)
				Expect(err).NotTo(HaveOccurred())
				providerConfig = &runtime.RawExtension{Raw: raw}
			}

			return &extensionsv1alpha1.Network{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "shoot",
					Namespace: namespace,
				},
				Spec: extensionsv1alpha1.NetworkSpec{
					DefaultSpec: extensionsv1alpha1.DefaultSpec{
						Type:           calico.Type,
						ProviderConfig: providerConfig,
					},
				},
				Status: extensionsv1alpha1.NetworkStatus{
					DefaultStatus: extensionsv1alpha1.DefaultStatus{
						LastOperation: lastOp,
					},
				},
			}
		}

		succeededOp = &gardencorev1beta1.LastOperation{
			Type:  gardencorev1beta1.LastOperationTypeReconcile,
			State: gardencorev1beta1.LastOperationStateSucceeded,
		}
	)

	Describe("#dnsRecordPredicate", func() {
		pred := dnsRecordPredicate()

		It("should accept Create for kube-apiserver DNSRecord with values", func() {
			rec := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			Expect(pred.Create(event.CreateEvent{Object: rec})).To(BeTrue())
		})

		It("should ignore Create for DNSRecord without values", func() {
			rec := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA)
			Expect(pred.Create(event.CreateEvent{Object: rec})).To(BeFalse())
		})

		It("should ignore Create for ingress DNSRecord", func() {
			rec := newDNSRecord(v1beta1constants.LabelDNSRecordIngress, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			Expect(pred.Create(event.CreateEvent{Object: rec})).To(BeFalse())
		})

		It("should accept Update when values change", func() {
			oldRec := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			newRec := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.2")
			Expect(pred.Update(event.UpdateEvent{ObjectOld: oldRec, ObjectNew: newRec})).To(BeTrue())
		})

		It("should accept Update when record type changes", func() {
			oldRec := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			newRec := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeCNAME, "lb.example.com")
			Expect(pred.Update(event.UpdateEvent{ObjectOld: oldRec, ObjectNew: newRec})).To(BeTrue())
		})

		It("should ignore Update when values and record type are unchanged", func() {
			oldRec := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			newRec := oldRec.DeepCopy()
			newRec.ResourceVersion = "2"
			Expect(pred.Update(event.UpdateEvent{ObjectOld: oldRec, ObjectNew: newRec})).To(BeFalse())
		})

		It("should ignore Delete and Generic events", func() {
			rec := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			Expect(pred.Delete(event.DeleteEvent{Object: rec})).To(BeFalse())
			Expect(pred.Generic(event.GenericEvent{Object: rec})).To(BeFalse())
		})
	})

	Describe("#Reconcile", func() {
		It("should annotate the calico Network for reconciliation on a self-hosted shoot when enabled via operator config", func() {
			dnsRecord := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			network := newNetwork(nil, succeededOp)
			c := fakeclient.NewClientBuilder().WithScheme(testScheme).WithObjects(
				newClusterObject(selfHostedShoot()),
				dnsRecord,
				network,
			).Build()

			r := &dnsRecordReconciler{
				client:                              c,
				kubeAPIServerGlobalNetworkSetConfig: &apisconfig.KubeAPIServerGlobalNetworkSetConfiguration{Enabled: ptr.To(true)},
			}

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(dnsRecord)})
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(reconcile.Result{}))

			updated := &extensionsv1alpha1.Network{}
			Expect(c.Get(ctx, client.ObjectKeyFromObject(network), updated)).To(Succeed())
			Expect(updated.Annotations).To(HaveKeyWithValue(v1beta1constants.GardenerOperation, v1beta1constants.GardenerOperationReconcile))
		})

		It("should annotate the calico Network when enabled explicitly in Shoot NetworkConfig", func() {
			dnsRecord := newDNSRecord(v1beta1constants.LabelDNSRecordInternal, extensionsv1alpha1.DNSRecordTypeA, "10.0.0.10")
			network := newNetwork(&calicov1alpha1.NetworkConfig{
				KubeAPIServerGlobalNetworkSet: &calicov1alpha1.KubeAPIServerGlobalNetworkSet{Enabled: ptr.To(true)},
			}, succeededOp)
			c := fakeclient.NewClientBuilder().WithScheme(testScheme).WithObjects(
				newClusterObject(selfHostedShoot()),
				dnsRecord,
				network,
			).Build()

			r := &dnsRecordReconciler{client: c}

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(dnsRecord)})
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(reconcile.Result{}))

			updated := &extensionsv1alpha1.Network{}
			Expect(c.Get(ctx, client.ObjectKeyFromObject(network), updated)).To(Succeed())
			Expect(updated.Annotations).To(HaveKeyWithValue(v1beta1constants.GardenerOperation, v1beta1constants.GardenerOperationReconcile))
		})

		It("should not annotate the Network on a hosted shoot", func() {
			dnsRecord := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			network := newNetwork(nil, succeededOp)
			hostedShoot := &gardencorev1beta1.Shoot{
				Spec: gardencorev1beta1.ShootSpec{
					Provider: gardencorev1beta1.Provider{
						Workers: []gardencorev1beta1.Worker{{Name: "worker"}},
					},
				},
			}
			c := fakeclient.NewClientBuilder().WithScheme(testScheme).WithObjects(
				newClusterObject(hostedShoot),
				dnsRecord,
				network,
			).Build()

			r := &dnsRecordReconciler{
				client:                              c,
				kubeAPIServerGlobalNetworkSetConfig: &apisconfig.KubeAPIServerGlobalNetworkSetConfiguration{Enabled: ptr.To(true)},
			}

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(dnsRecord)})
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(reconcile.Result{}))

			updated := &extensionsv1alpha1.Network{}
			Expect(c.Get(ctx, client.ObjectKeyFromObject(network), updated)).To(Succeed())
			Expect(updated.Annotations).NotTo(HaveKey(v1beta1constants.GardenerOperation))
		})

		It("should not annotate the Network when kubeAPIServerGlobalNetworkSet is disabled", func() {
			dnsRecord := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			network := newNetwork(&calicov1alpha1.NetworkConfig{
				KubeAPIServerGlobalNetworkSet: &calicov1alpha1.KubeAPIServerGlobalNetworkSet{Enabled: ptr.To(false)},
			}, succeededOp)
			c := fakeclient.NewClientBuilder().WithScheme(testScheme).WithObjects(
				newClusterObject(selfHostedShoot()),
				dnsRecord,
				network,
			).Build()

			r := &dnsRecordReconciler{
				client:                              c,
				kubeAPIServerGlobalNetworkSetConfig: &apisconfig.KubeAPIServerGlobalNetworkSetConfiguration{Enabled: ptr.To(true)},
			}

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(dnsRecord)})
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(reconcile.Result{}))

			updated := &extensionsv1alpha1.Network{}
			Expect(c.Get(ctx, client.ObjectKeyFromObject(network), updated)).To(Succeed())
			Expect(updated.Annotations).NotTo(HaveKey(v1beta1constants.GardenerOperation))
		})

		It("should requeue if the Network is currently processing a reconciliation", func() {
			dnsRecord := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			network := newNetwork(nil, &gardencorev1beta1.LastOperation{
				Type:  gardencorev1beta1.LastOperationTypeReconcile,
				State: gardencorev1beta1.LastOperationStateProcessing,
			})
			c := fakeclient.NewClientBuilder().WithScheme(testScheme).WithObjects(
				newClusterObject(selfHostedShoot()),
				dnsRecord,
				network,
			).Build()

			r := &dnsRecordReconciler{
				client:                              c,
				kubeAPIServerGlobalNetworkSetConfig: &apisconfig.KubeAPIServerGlobalNetworkSetConfiguration{Enabled: ptr.To(true)},
			}

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(dnsRecord)})
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(reconcile.Result{RequeueAfter: requeueAfterNetworkBusy}))

			updated := &extensionsv1alpha1.Network{}
			Expect(c.Get(ctx, client.ObjectKeyFromObject(network), updated)).To(Succeed())
			Expect(updated.Annotations).NotTo(HaveKey(v1beta1constants.GardenerOperation))
		})

		It("should skip a migrated Network", func() {
			dnsRecord := newDNSRecord(v1beta1constants.LabelDNSRecordExternal, extensionsv1alpha1.DNSRecordTypeA, "192.0.2.1")
			network := newNetwork(nil, &gardencorev1beta1.LastOperation{
				Type:  gardencorev1beta1.LastOperationTypeMigrate,
				State: gardencorev1beta1.LastOperationStateSucceeded,
			})
			c := fakeclient.NewClientBuilder().WithScheme(testScheme).WithObjects(
				newClusterObject(selfHostedShoot()),
				dnsRecord,
				network,
			).Build()

			r := &dnsRecordReconciler{
				client:                              c,
				kubeAPIServerGlobalNetworkSetConfig: &apisconfig.KubeAPIServerGlobalNetworkSetConfiguration{Enabled: ptr.To(true)},
			}

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(dnsRecord)})
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(reconcile.Result{}))

			updated := &extensionsv1alpha1.Network{}
			Expect(c.Get(ctx, client.ObjectKeyFromObject(network), updated)).To(Succeed())
			Expect(updated.Annotations).NotTo(HaveKey(v1beta1constants.GardenerOperation))
		})

		It("should do nothing when DNSRecord is not found", func() {
			c := fakeclient.NewClientBuilder().WithScheme(testScheme).Build()
			r := &dnsRecordReconciler{client: c}

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: namespace, Name: "missing"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(reconcile.Result{}))
		})
	})
})
