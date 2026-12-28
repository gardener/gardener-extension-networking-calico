// SPDX-FileCopyrightText: Contributors to the Gardener project
//
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	calicov1alpha1 "github.com/gardener/gardener-extension-networking-calico/pkg/apis/calico/v1alpha1"
	calicov1alpha1helper "github.com/gardener/gardener-extension-networking-calico/pkg/apis/calico/v1alpha1/helper"
	apisconfig "github.com/gardener/gardener-extension-networking-calico/pkg/apis/config"
	"github.com/gardener/gardener-extension-networking-calico/pkg/apiserverendpoints"
	"github.com/gardener/gardener-extension-networking-calico/pkg/calico"
)

const (
	// dnsRecordControllerName is the name of the controller watching kube-apiserver DNSRecords on self-hosted shoots.
	dnsRecordControllerName = "dnsrecord"
	// requeueAfterNetworkBusy is the delay before retrying when a Network reconciliation is already in progress.
	requeueAfterNetworkBusy = 5 * time.Second
)

// addDNSRecordController registers a controller that watches kube-apiserver DNSRecord resources and triggers a Network
// reconciliation for self-hosted shoots when kube-apiserver addresses appear or change.
//
// This solves two self-hosted shoot scenarios:
//  1. During `gardenadm init`, Network is reconciled before DNSRecords exist; once gardenadm creates the DNSRecords,
//     this controller triggers a Network reconciliation so the kube-apiserver GlobalNetworkSet is deployed.
//  2. At runtime, when `selfhostedshootexposure` updates the DNSRecords after control-plane node or load balancer IP
//     changes, this controller keeps the GlobalNetworkSet in sync.
func addDNSRecordController(mgr manager.Manager, opts AddOptions) error {
	r := &dnsRecordReconciler{
		client:                              mgr.GetClient(),
		kubeAPIServerGlobalNetworkSetConfig: opts.KubeAPIServerGlobalNetworkSet,
	}

	return builder.
		ControllerManagedBy(mgr).
		Named(dnsRecordControllerName).
		WithOptions(opts.Controller).
		For(&extensionsv1alpha1.DNSRecord{}, builder.WithPredicates(dnsRecordPredicate())).
		Complete(r)
}

func dnsRecordPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			dnsRecord, ok := e.Object.(*extensionsv1alpha1.DNSRecord)
			return ok && apiserverendpoints.IsKubeAPIServerDNSRecord(dnsRecord) && len(dnsRecord.Spec.Values) > 0
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldObj, okOld := e.ObjectOld.(*extensionsv1alpha1.DNSRecord)
			newObj, okNew := e.ObjectNew.(*extensionsv1alpha1.DNSRecord)
			if !okOld || !okNew || !apiserverendpoints.IsKubeAPIServerDNSRecord(newObj) || len(newObj.Spec.Values) == 0 {
				return false
			}
			return !apiserverendpoints.IsKubeAPIServerDNSRecord(oldObj) ||
				oldObj.Spec.RecordType != newObj.Spec.RecordType ||
				!slices.Equal(oldObj.Spec.Values, newObj.Spec.Values)
		},
		DeleteFunc: func(_ event.DeleteEvent) bool {
			return false
		},
		GenericFunc: func(_ event.GenericEvent) bool {
			return false
		},
	}
}

type dnsRecordReconciler struct {
	client                              client.Client
	kubeAPIServerGlobalNetworkSetConfig *apisconfig.KubeAPIServerGlobalNetworkSetConfiguration
}

func (r *dnsRecordReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := logf.FromContext(ctx)

	dnsRecord := &extensionsv1alpha1.DNSRecord{}
	if err := r.client.Get(ctx, req.NamespacedName, dnsRecord); err != nil {
		if apierrors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, fmt.Errorf("failed to get DNSRecord %s: %w", req.NamespacedName, err)
	}

	if dnsRecord.DeletionTimestamp != nil || !apiserverendpoints.IsKubeAPIServerDNSRecord(dnsRecord) || len(dnsRecord.Spec.Values) == 0 {
		return reconcile.Result{}, nil
	}

	cluster, err := extensionscontroller.GetCluster(ctx, r.client, req.Namespace)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, fmt.Errorf("failed to get Cluster %q: %w", req.Namespace, err)
	}

	// Hosted shoots have their DNSRecords reconciled before Network by gardenlet; only self-hosted shoots need
	// DNSRecord-driven Network reconciliations.
	if !isSelfHostedShoot(cluster) || extensionscontroller.IsFailed(cluster) || extensionscontroller.IsHibernationEnabled(cluster) {
		return reconcile.Result{}, nil
	}

	networkList := &extensionsv1alpha1.NetworkList{}
	if err := r.client.List(ctx, networkList, client.InNamespace(req.Namespace)); err != nil {
		return reconcile.Result{}, fmt.Errorf("failed to list Network resources in namespace %q: %w", req.Namespace, err)
	}

	var requeue bool
	for i := range networkList.Items {
		network := &networkList.Items[i]
		if network.Spec.Type != calico.Type || network.DeletionTimestamp != nil {
			continue
		}

		var networkConfig *calicov1alpha1.NetworkConfig
		if network.Spec.ProviderConfig != nil {
			networkConfig, err = calicov1alpha1helper.CalicoNetworkConfigFromNetworkResource(network)
			if err != nil {
				return reconcile.Result{}, fmt.Errorf("failed to decode NetworkConfig for Network %s: %w", client.ObjectKeyFromObject(network), err)
			}
		}

		if !wantsKubeAPIServerGlobalNetworkSet(cluster, networkConfig, r.kubeAPIServerGlobalNetworkSetConfig) {
			continue
		}

		if network.Status.LastOperation != nil && network.Status.LastOperation.Type == gardencorev1beta1.LastOperationTypeMigrate {
			continue
		}

		// If a reconciliation is already requested or running, requeue so that the updated DNSRecord values are
		// guaranteed to be picked up once the ongoing reconciliation finishes.
		if network.Annotations[v1beta1constants.GardenerOperation] != "" ||
			network.Status.LastOperation == nil ||
			network.Status.LastOperation.State == gardencorev1beta1.LastOperationStateProcessing {
			requeue = true
			continue
		}

		patch := client.MergeFrom(network.DeepCopy())
		metav1.SetMetaDataAnnotation(&network.ObjectMeta, v1beta1constants.GardenerOperation, v1beta1constants.GardenerOperationReconcile)
		if err := r.client.Patch(ctx, network, patch); err != nil {
			return reconcile.Result{}, fmt.Errorf("failed to annotate Network %s for reconciliation after DNSRecord %s change: %w",
				client.ObjectKeyFromObject(network), req.NamespacedName, err)
		}

		log.Info("Annotated Network for reconciliation after kube-apiserver DNSRecord update",
			"network", client.ObjectKeyFromObject(network), "dnsRecord", req.NamespacedName)
	}

	if requeue {
		return reconcile.Result{RequeueAfter: requeueAfterNetworkBusy}, nil
	}

	return reconcile.Result{}, nil
}
