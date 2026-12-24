/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
)

var _ = Describe("FleetUpgrade Controller", func() {
	Context("When reconciling a resource", func() {
		const (
			resourceName      = "test-resource"
			resourceNamespace = "default"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      resourceName,
			Namespace: resourceNamespace,
		}
		fleetupgrade := &upgradesv1alpha1.FleetUpgrade{}

		BeforeEach(func() {
			By("creating the custom resource for the Kind FleetUpgrade")
			err := k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)
			if err != nil && errors.IsNotFound(err) {
				resource := &upgradesv1alpha1.FleetUpgrade{
					ObjectMeta: metav1.ObjectMeta{
						Name:      resourceName,
						Namespace: resourceNamespace,
					},
					Spec: upgradesv1alpha1.FleetUpgradeSpec{
						TargetVersion: "1.5.0",
						Waves:         []upgradesv1alpha1.Wave{{Name: "all", Percent: 100}},
						HealthGate:    upgradesv1alpha1.HealthGate{MaxErrorPercent: 5},
					},
				}
				Expect(k8sClient.Create(ctx, resource)).To(Succeed())
			}
		})

		AfterEach(func() {
			// TODO(user): Cleanup logic after each test, like removing the resource instance.
			resource := &upgradesv1alpha1.FleetUpgrade{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance FleetUpgrade")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})
		It("should successfully reconcile the resource", func() {
			By("Reconciling the created resource")
			controllerReconciler := &FleetUpgradeReconciler{
				Client:   k8sClient,
				Scheme:   k8sClient.Scheme(),
				Recorder: events.NewFakeRecorder(10),
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())

			By("checking the status: prechecks passed (none are configured), so it started")
			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseProgressing))
			Expect(got.Status.CurrentWave).To(BeZero())
			Expect(meta.IsStatusConditionTrue(got.Status.Conditions, "PrechecksPassed")).To(BeTrue())
			Expect(meta.IsStatusConditionTrue(got.Status.Conditions, "Progressing")).To(BeTrue())
		})

		It("should move only the first wave's workloads to the target version", func() {
			labels := map[string]string{"app": "demo"}
			for _, name := range []string{"web-a", "web-b", "web-c"} {
				d := &appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: resourceNamespace, Labels: labels},
					Spec: appsv1.DeploymentSpec{
						Selector: &metav1.LabelSelector{MatchLabels: labels},
						Template: corev1.PodTemplateSpec{
							ObjectMeta: metav1.ObjectMeta{Labels: labels},
							Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:1.0.0"}}},
						},
					},
				}
				Expect(k8sClient.Create(ctx, d)).To(Succeed())
				DeferCleanup(func() { Expect(k8sClient.Delete(ctx, d)).To(Succeed()) })
			}

			By("selecting them with two waves: 40% of 3 workloads is 2, then all 3")
			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Selector = metav1.LabelSelector{MatchLabels: labels}
			fleetupgrade.Spec.TargetVersion = "v2"
			fleetupgrade.Spec.Waves = []upgradesv1alpha1.Wave{{Name: "first", Percent: 40}, {Name: "rest", Percent: 100}}
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			r := &FleetUpgradeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
			imageOf := func(name string) string {
				var d appsv1.Deployment
				Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: resourceNamespace, Name: name}, &d)).To(Succeed())
				return d.Spec.Template.Spec.Containers[0].Image
			}

			// The first reconcile starts the upgrade and applies wave 0; the second changes nothing.
			for range 2 {
				_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
				Expect(imageOf("web-a")).To(Equal("app:v2"))
				Expect(imageOf("web-b")).To(Equal("app:v2"))
				Expect(imageOf("web-c")).To(Equal("app:1.0.0"))
			}
		})

		It("should fail when the waves cannot be planned", func() {
			By("updating the resource to a wave list that does not end at 100")
			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Waves = []upgradesv1alpha1.Wave{{Name: "canary", Percent: 10}, {Name: "half", Percent: 50}}
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			recorder := events.NewFakeRecorder(10)
			r := &FleetUpgradeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder}
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseFailed))
			cond := meta.FindStatusCondition(got.Status.Conditions, "Progressing")
			Expect(cond).NotTo(BeNil())
			Expect(cond.Reason).To(Equal("InvalidWaves"))
			Expect(cond.Message).To(ContainSubstring("must be 100"))
		})
	})
})
