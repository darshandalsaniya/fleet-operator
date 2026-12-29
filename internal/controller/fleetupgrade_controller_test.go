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
	stderrors "errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
	"fleet-operator/internal/healthgate"
)

type fakeGate struct {
	res healthgate.Result
	err error
}

func (f *fakeGate) Check(_ context.Context, _ string, _ int32) (healthgate.Result, error) {
	return f.res, f.err
}

var _ = Describe("FleetUpgrade Controller", func() {
	Context("When reconciling a resource", func() {
		const (
			resourceName      = "test-resource"
			resourceNamespace = "default"
			waveAll           = "all"
			testApp           = "app"
			testWebA          = "web-a"
			testAppImageV1    = "app:1.0.0"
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
						Waves:         []upgradesv1alpha1.Wave{{Name: waveAll, Percent: 100}},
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
				Clock:    clocktesting.NewFakeClock(time.Now()),
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())

			By("checking the status: prechecks passed (none are configured); one wave, no bake time, nothing to move, so it succeeds")
			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseSucceeded))
			Expect(meta.IsStatusConditionTrue(got.Status.Conditions, "PrechecksPassed")).To(BeTrue())
			Expect(meta.IsStatusConditionFalse(got.Status.Conditions, "Progressing")).To(BeTrue())
		})

		It("should roll the waves out in order and succeed", func() {
			labels := map[string]string{testApp: "demo"}
			for _, name := range []string{testWebA, "web-b", "web-c"} {
				d := &appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: resourceNamespace, Labels: labels},
					Spec: appsv1.DeploymentSpec{
						Selector: &metav1.LabelSelector{MatchLabels: labels},
						Template: corev1.PodTemplateSpec{
							ObjectMeta: metav1.ObjectMeta{Labels: labels},
							Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: testApp, Image: testAppImageV1}}},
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
			fleetupgrade.Spec.BakeTime = &metav1.Duration{Duration: 10 * time.Minute}
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			clk := clocktesting.NewFakeClock(time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
			r := &FleetUpgradeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10), Clock: clk}
			imageOf := func(name string) string {
				var d appsv1.Deployment
				Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: resourceNamespace, Name: name}, &d)).To(Succeed())
				return d.Spec.Template.Spec.Containers[0].Image
			}

			// The first reconcile starts the upgrade and applies wave 0; the second changes nothing.
			for range 2 {
				res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
				Expect(err).NotTo(HaveOccurred())
				Expect(imageOf(testWebA)).To(Equal("app:v2"))
				Expect(imageOf("web-b")).To(Equal("app:v2"))
				Expect(imageOf("web-c")).To(Equal(testAppImageV1))
				Expect(res.RequeueAfter).To(Equal(10*time.Minute), "bake time has just started")
			}

			By("waiting out the bake time: the requeue shrinks, then stops")
			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.WaveAppliedAt).NotTo(BeNil())
			Expect(got.Status.WaveAppliedAt.Time.Equal(clk.Now())).To(BeTrue())

			clk.Step(4 * time.Minute)
			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(6 * time.Minute))

			By("moving to wave 1 once wave 0 has baked")
			clk.Step(6 * time.Minute)
			res, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseProgressing))
			Expect(got.Status.CurrentWave).To(Equal(int32(1)))
			Expect(got.Status.WaveAppliedAt).To(BeNil())
			Expect(imageOf("web-c")).To(Equal(testAppImageV1), "wave 1 is not applied until the next reconcile")

			By("applying wave 1, baking it, and succeeding")
			res, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(imageOf("web-c")).To(Equal("app:v2"))
			Expect(res.RequeueAfter).To(Equal(10 * time.Minute))

			clk.Step(10 * time.Minute)
			res, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseSucceeded))
			Expect(meta.IsStatusConditionTrue(got.Status.Conditions, "Ready")).To(BeTrue())

			By("doing nothing once it has succeeded")
			rv := got.ResourceVersion
			_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.ResourceVersion).To(Equal(rv))
		})

		It("should fail when the waves cannot be planned", func() {
			By("updating the resource to a wave list that does not end at 100")
			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Waves = []upgradesv1alpha1.Wave{{Name: "canary", Percent: 10}, {Name: "half", Percent: 50}}
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			recorder := events.NewFakeRecorder(10)
			r := &FleetUpgradeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder, Clock: clocktesting.NewFakeClock(time.Now())}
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

		It("should advance and succeed when the health gate passes", func() {
			recorder := events.NewFakeRecorder(10)
			gate := &fakeGate{res: healthgate.Result{Passed: true, HasData: true, ErrorPercent: 0, Message: "error rate 0.00% within limit 5%"}}
			r := &FleetUpgradeReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder,
				Clock: clocktesting.NewFakeClock(time.Now()), HealthGate: gate,
			}
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseSucceeded))
			Expect(meta.IsStatusConditionTrue(got.Status.Conditions, "HealthGatePassed")).To(BeTrue())
		})

		It("should pause when the health gate fails with Manual rollback policy and stay paused", func() {
			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.RollbackPolicy = upgradesv1alpha1.RollbackPolicyManual
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			recorder := events.NewFakeRecorder(10)
			gate := &fakeGate{res: healthgate.Result{Passed: false, HasData: true, ErrorPercent: 27, Message: "error rate 27.00% exceeds limit 5%"}}
			r := &FleetUpgradeReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder,
				Clock: clocktesting.NewFakeClock(time.Now()), HealthGate: gate,
			}
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhasePaused))
			Expect(meta.IsStatusConditionFalse(got.Status.Conditions, "HealthGatePassed")).To(BeTrue())
			Expect(meta.FindStatusCondition(got.Status.Conditions, "Progressing").Reason).To(Equal("HealthGateFailed"))

			rv := got.ResourceVersion
			_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.ResourceVersion).To(Equal(rv))
		})

		It("should snapshot previous images and roll back automatically when the health gate fails", func() {
			labels := map[string]string{testApp: "rollback-demo"}
			for _, name := range []string{testWebA, "web-b"} {
				d := &appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: resourceNamespace, Labels: labels},
					Spec: appsv1.DeploymentSpec{
						Selector: &metav1.LabelSelector{MatchLabels: labels},
						Template: corev1.PodTemplateSpec{
							ObjectMeta: metav1.ObjectMeta{Labels: labels},
							Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: testApp, Image: testAppImageV1}}},
						},
					},
				}
				Expect(k8sClient.Create(ctx, d)).To(Succeed())
				DeferCleanup(func() { Expect(k8sClient.Delete(ctx, d)).To(Succeed()) })
			}

			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Selector = metav1.LabelSelector{MatchLabels: labels}
			fleetupgrade.Spec.TargetVersion = "v3"
			fleetupgrade.Spec.Waves = []upgradesv1alpha1.Wave{{Name: "canary", Percent: 50}, {Name: waveAll, Percent: 100}}
			// RollbackPolicy omitted to also cover default Auto behavior.
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			gate := &fakeGate{res: healthgate.Result{Passed: false, HasData: true, ErrorPercent: 30, Message: "error rate 30.00% exceeds limit 5%"}}
			r := &FleetUpgradeReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10),
				Clock: clocktesting.NewFakeClock(time.Now()), HealthGate: gate,
			}

			// First reconcile snapshots PreviousImages and persists PhaseRollingBack;
			// the watch-triggered second reconcile executes Restore and marks Failed.
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseRollingBack))
			Expect(got.Status.PreviousImages).To(Equal(map[string]string{"Deployment/web-a": testAppImageV1}))

			_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			imageOf := func(name string) string {
				var d appsv1.Deployment
				Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: resourceNamespace, Name: name}, &d)).To(Succeed())
				return d.Spec.Template.Spec.Containers[0].Image
			}
			Expect(imageOf(testWebA)).To(Equal(testAppImageV1))
			Expect(imageOf("web-b")).To(Equal(testAppImageV1))

			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseFailed))
			Expect(got.Status.PreviousImages).To(Equal(map[string]string{"Deployment/web-a": testAppImageV1}))
			Expect(got.Status.WaveAppliedAt).To(BeNil())
			Expect(meta.IsStatusConditionFalse(got.Status.Conditions, "HealthGatePassed")).To(BeTrue())
			Expect(meta.FindStatusCondition(got.Status.Conditions, "Progressing").Reason).To(Equal("RolledBack"))
			Expect(meta.FindStatusCondition(got.Status.Conditions, "Ready").Reason).To(Equal("RolledBack"))

			// Idempotent: reconciling Failed changes nothing.
			rv := got.ResourceVersion
			_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.ResourceVersion).To(Equal(rv))
		})

		It("should resume rollback from PhaseRollingBack without calling the health gate", func() {
			labels := map[string]string{testApp: "resume-rb"}
			d := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: resourceNamespace, Labels: labels},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{MatchLabels: labels},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: labels},
						Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: testApp, Image: "app:v3"}}},
					},
				},
			}
			Expect(k8sClient.Create(ctx, d)).To(Succeed())
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, d)).To(Succeed()) })

			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Selector = metav1.LabelSelector{MatchLabels: labels}
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			fleetupgrade.Status.Phase = upgradesv1alpha1.PhaseRollingBack
			fleetupgrade.Status.PreviousImages = map[string]string{"Deployment/api": "app:v2"}
			Expect(k8sClient.Status().Update(ctx, fleetupgrade)).To(Succeed())

			// HealthGate returns an error if called; rollback must not touch it.
			gate := &fakeGate{err: stderrors.New("should not be called")}
			r := &FleetUpgradeReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10),
				Clock: clocktesting.NewFakeClock(time.Now()), HealthGate: gate,
			}

			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			var updated appsv1.Deployment
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: resourceNamespace, Name: "api"}, &updated)).To(Succeed())
			Expect(updated.Spec.Template.Spec.Containers[0].Image).To(Equal("app:v2"))

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseFailed))
			Expect(meta.FindStatusCondition(got.Status.Conditions, "Progressing").Reason).To(Equal("RolledBack"))
		})

		It("should pause and resume mid-bake without losing remaining bake time", func() {
			labels := map[string]string{testApp: "pause-demo"}
			for _, name := range []string{testWebA, "web-b"} {
				d := &appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: resourceNamespace, Labels: labels},
					Spec: appsv1.DeploymentSpec{
						Selector: &metav1.LabelSelector{MatchLabels: labels},
						Template: corev1.PodTemplateSpec{
							ObjectMeta: metav1.ObjectMeta{Labels: labels},
							Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: testApp, Image: "app:v1"}}},
						},
					},
				}
				Expect(k8sClient.Create(ctx, d)).To(Succeed())
				DeferCleanup(func() { Expect(k8sClient.Delete(ctx, d)).To(Succeed()) })
			}

			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Selector = metav1.LabelSelector{MatchLabels: labels}
			fleetupgrade.Spec.TargetVersion = "v2"
			fleetupgrade.Spec.Waves = []upgradesv1alpha1.Wave{{Name: "first", Percent: 50}, {Name: waveAll, Percent: 100}}
			fleetupgrade.Spec.BakeTime = &metav1.Duration{Duration: 10 * time.Minute}
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			clk := clocktesting.NewFakeClock(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC))
			r := &FleetUpgradeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10), Clock: clk}

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(10 * time.Minute))

			// Pause after 4 minutes of baking.
			clk.Step(4 * time.Minute)
			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Paused = true
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			res, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhasePaused))
			Expect(meta.FindStatusCondition(got.Status.Conditions, "Progressing").Reason).To(Equal("PausedByUser"))
			Expect(got.Status.WaveAppliedAt).NotTo(BeNil())

			// Idempotent while paused.
			rv := got.ResourceVersion
			_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.ResourceVersion).To(Equal(rv))

			// Resume: remaining bake time (6m) is preserved.
			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Paused = false
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			res, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(6 * time.Minute))
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseProgressing))
			Expect(meta.FindStatusCondition(got.Status.Conditions, "Progressing").Reason).To(Equal("Resumed"))
		})

		It("should pause while Pending and resume to start normally", func() {
			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Paused = true
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			r := &FleetUpgradeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10), Clock: clocktesting.NewFakeClock(time.Now())}
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhasePaused))
			Expect(meta.FindStatusCondition(got.Status.Conditions, "Progressing").Reason).To(Equal("PausedByUser"))

			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Paused = false
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())

			_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseSucceeded))
		})

		It("should not let spec.paused interrupt PhaseRollingBack or override a Manual health-gate pause", func() {
			// Case 1: RollingBack still completes even with spec.paused=true.
			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Paused = true
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())
			fleetupgrade.Status.Phase = upgradesv1alpha1.PhaseRollingBack
			Expect(k8sClient.Status().Update(ctx, fleetupgrade)).To(Succeed())

			r := &FleetUpgradeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10), Clock: clocktesting.NewFakeClock(time.Now())}
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseFailed))

			// Case 2: HealthGateFailed pause is not cleared when spec.paused=false.
			Expect(k8sClient.Get(ctx, typeNamespacedName, fleetupgrade)).To(Succeed())
			fleetupgrade.Spec.Paused = false
			Expect(k8sClient.Update(ctx, fleetupgrade)).To(Succeed())
			fleetupgrade.Status.Phase = upgradesv1alpha1.PhasePaused
			meta.SetStatusCondition(&fleetupgrade.Status.Conditions, metav1.Condition{
				Type: "Progressing", Status: metav1.ConditionFalse, Reason: "HealthGateFailed",
				Message: "error rate too high", ObservedGeneration: fleetupgrade.Generation,
			})
			Expect(k8sClient.Status().Update(ctx, fleetupgrade)).To(Succeed())

			_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhasePaused))
			Expect(meta.FindStatusCondition(got.Status.Conditions, "Progressing").Reason).To(Equal("HealthGateFailed"))
		})

		It("should requeue when the health gate has no traffic data", func() {
			gate := &fakeGate{res: healthgate.Result{HasData: false, Message: "no traffic data for version 1.5.0"}}
			r := &FleetUpgradeReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10),
				Clock: clocktesting.NewFakeClock(time.Now()), HealthGate: gate,
			}
			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(30 * time.Second))

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseProgressing))
			cond := meta.FindStatusCondition(got.Status.Conditions, "HealthGatePassed")
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionUnknown))
			Expect(cond.Reason).To(Equal("NoData"))
		})

		It("should return an error when the health gate cannot run", func() {
			gate := &fakeGate{err: stderrors.New("prometheus unreachable")}
			r := &FleetUpgradeReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10),
				Clock: clocktesting.NewFakeClock(time.Now()), HealthGate: gate,
			}
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).To(MatchError("prometheus unreachable"))

			var got upgradesv1alpha1.FleetUpgrade
			Expect(k8sClient.Get(ctx, typeNamespacedName, &got)).To(Succeed())
			Expect(got.Status.Phase).NotTo(Equal(upgradesv1alpha1.PhaseSucceeded))
			Expect(got.Status.Phase).NotTo(Equal(upgradesv1alpha1.PhasePaused))
		})
	})
})
