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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	upgradesv1alpha1 "fleet-operator/api/v1alpha1"
	"fleet-operator/internal/healthgate"
	"fleet-operator/internal/precheck"
)

func createReadyDeployment(ctx context.Context, ns, name string, labels map[string]string) {
	GinkgoHelper()
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: new(int32(1)),
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:1.0.0"}}},
			},
		},
	}
	Expect(k8sClient.Create(ctx, d)).To(Succeed())
	// envtest has no kube-controller-manager, so seed Ready status for ReplicaHealth precheck.
	d.Status.Replicas = 1
	d.Status.ReadyReplicas = 1
	d.Status.UpdatedReplicas = 1
	d.Status.AvailableReplicas = 1
	d.Status.ObservedGeneration = d.Generation
	Expect(k8sClient.Status().Update(ctx, d)).To(Succeed())
}

func startTestManager(parentCtx context.Context, ns string, gate healthgate.Checker) {
	GinkgoHelper()
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 k8sClient.Scheme(),
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Cache:                  cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
		Controller:             config.Controller{SkipNameValidation: new(true)},
	})
	Expect(err).NotTo(HaveOccurred())

	c := mgr.GetClient()
	Expect((&FleetUpgradeReconciler{
		Client:   c,
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorder("fleetupgrade-controller"),
		Clock:    clock.RealClock{},
		Prechecks: []precheck.Check{
			&precheck.ReplicaHealth{Reader: c},
			&precheck.Version{Reader: c},
			&precheck.NoConcurrentUpgrade{Reader: c},
		},
		HealthGate: gate,
	}).SetupWithManager(mgr)).To(Succeed())

	mgrCtx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	go func() {
		defer GinkgoRecover()
		defer close(done)
		Expect(mgr.Start(mgrCtx)).To(Succeed())
	}()
	DeferCleanup(func() {
		cancel()
		Eventually(done, 10*time.Second).Should(BeClosed())
	})
	Expect(mgr.GetCache().WaitForCacheSync(mgrCtx)).To(BeTrue())
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

var _ = Describe("FleetUpgrade Integration (Manager watch loop)", func() {
	const timeout = 15 * time.Second
	const poll = 100 * time.Millisecond

	createNamespace := func(prefix string) string {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() {
			_ = k8sClient.Delete(ctx, ns)
		})
		return ns.Name
	}

	It("should reconcile waves end-to-end through a real Manager and succeed", func() {
		ns := createNamespace("int-happy")
		labels := map[string]string{"app": "int-demo"}
		for _, name := range []string{"web-a", "web-b"} {
			createReadyDeployment(ctx, ns, name, labels)
		}

		gate := &fakeGate{res: healthgate.Result{Passed: true, HasData: true, ErrorPercent: 0, Message: "error rate 0.00% within limit 5%"}}
		startTestManager(ctx, ns, gate)

		fu := &upgradesv1alpha1.FleetUpgrade{
			ObjectMeta: metav1.ObjectMeta{Name: "happy-rollout", Namespace: ns},
			Spec: upgradesv1alpha1.FleetUpgradeSpec{
				Selector:      metav1.LabelSelector{MatchLabels: labels},
				TargetVersion: "1.1.0",
				Waves:         []upgradesv1alpha1.Wave{{Name: "canary", Percent: 50}, {Name: "all", Percent: 100}},
				BakeTime:      &metav1.Duration{Duration: 100 * time.Millisecond},
				HealthGate:    upgradesv1alpha1.HealthGate{MaxErrorPercent: 5},
			},
		}
		Expect(k8sClient.Create(ctx, fu)).To(Succeed())

		Eventually(func(g Gomega) {
			var got upgradesv1alpha1.FleetUpgrade
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &got)).To(Succeed())
			g.Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseSucceeded))
		}, timeout, poll).Should(Succeed())

		for _, name := range []string{"web-a", "web-b"} {
			var d appsv1.Deployment
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &d)).To(Succeed())
			Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal("app:1.1.0"))
		}
	})

	It("should snapshot previous images and roll back automatically through a real Manager", func() {
		ns := createNamespace("int-rb")
		labels := map[string]string{"app": "int-rb"}
		for _, name := range []string{"web-a", "web-b"} {
			createReadyDeployment(ctx, ns, name, labels)
		}

		gate := &fakeGate{res: healthgate.Result{Passed: false, HasData: true, ErrorPercent: 30, Message: "error rate 30.00% exceeds limit 5%"}}
		startTestManager(ctx, ns, gate)

		fu := &upgradesv1alpha1.FleetUpgrade{
			ObjectMeta: metav1.ObjectMeta{Name: "bad-rollout", Namespace: ns},
			Spec: upgradesv1alpha1.FleetUpgradeSpec{
				Selector:       metav1.LabelSelector{MatchLabels: labels},
				TargetVersion:  "1.1.0",
				Waves:          []upgradesv1alpha1.Wave{{Name: "canary", Percent: 50}, {Name: "all", Percent: 100}},
				BakeTime:       &metav1.Duration{Duration: 50 * time.Millisecond},
				HealthGate:     upgradesv1alpha1.HealthGate{MaxErrorPercent: 5},
				RollbackPolicy: upgradesv1alpha1.RollbackPolicyAuto,
			},
		}
		Expect(k8sClient.Create(ctx, fu)).To(Succeed())

		Eventually(func(g Gomega) {
			var got upgradesv1alpha1.FleetUpgrade
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &got)).To(Succeed())
			g.Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseFailed))
			g.Expect(got.Status.PreviousImages).To(Equal(map[string]string{"Deployment/web-a": "app:1.0.0"}))
		}, timeout, poll).Should(Succeed())

		for _, name := range []string{"web-a", "web-b"} {
			var d appsv1.Deployment
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &d)).To(Succeed())
			Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal("app:1.0.0"))
		}
	})

	It("should elect one leader at a time and fail over immediately on cancel", func() {
		ns := createNamespace("int-le")
		leaseDuration := 10 * time.Second
		renewDeadline := 5 * time.Second
		retryPeriod := 200 * time.Millisecond

		newLeaderMgr := func() (ctrl.Manager, context.CancelFunc, <-chan struct{}) {
			mgr, err := ctrl.NewManager(cfg, ctrl.Options{
				Scheme:                        k8sClient.Scheme(),
				Metrics:                       metricsserver.Options{BindAddress: "0"},
				HealthProbeBindAddress:        "0",
				LeaderElection:                true,
				LeaderElectionNamespace:       ns,
				LeaderElectionID:              "test-fleet-leader",
				LeaderElectionReleaseOnCancel: true,
				LeaseDuration:                 &leaseDuration,
				RenewDeadline:                 &renewDeadline,
				RetryPeriod:                   &retryPeriod,
			})
			Expect(err).NotTo(HaveOccurred())
			mCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				defer close(done)
				Expect(mgr.Start(mCtx)).To(Succeed())
			}()
			DeferCleanup(func() {
				cancel()
				Eventually(done, 10*time.Second).Should(BeClosed())
			})
			return mgr, cancel, done
		}

		mgr1, cancel1, done1 := newLeaderMgr()
		mgr2, cancel2, done2 := newLeaderMgr()

		// Wait until one manager becomes leader.
		Eventually(func() bool {
			return isClosed(mgr1.Elected()) || isClosed(mgr2.Elected())
		}, timeout, poll).Should(BeTrue())

		var leaderCancel context.CancelFunc
		var leaderDone <-chan struct{}
		var standby ctrl.Manager
		if isClosed(mgr1.Elected()) {
			leaderCancel, leaderDone, standby = cancel1, done1, mgr2
		} else {
			leaderCancel, leaderDone, standby = cancel2, done2, mgr1
		}

		// The standby must not acquire leadership while the leader is active.
		Consistently(func() bool {
			return isClosed(standby.Elected())
		}, 1*time.Second, poll).Should(BeFalse())

		// Canceling the leader releases the Lease immediately (< LeaseDuration=10s).
		leaderCancel()
		Eventually(leaderDone, 5*time.Second).Should(BeClosed())
		Eventually(standby.Elected(), 3*time.Second).Should(BeClosed())
	})

	It("should block on failing prechecks, wait for healing, then proceed and succeed", func() {
		ns := createNamespace("int-precheck")
		labels := map[string]string{"app": "int-precheck"}
		d := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web-a", Namespace: ns, Labels: labels},
			Spec: appsv1.DeploymentSpec{
				Replicas: new(int32(1)),
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:1.0.0"}}},
				},
			},
		}
		// Leave Status unready so ReplicaHealth blocks.
		Expect(k8sClient.Create(ctx, d)).To(Succeed())

		gate := &fakeGate{res: healthgate.Result{Passed: true, HasData: true, ErrorPercent: 0, Message: "error rate 0.00% within limit 5%"}}
		startTestManager(ctx, ns, gate)

		fu := &upgradesv1alpha1.FleetUpgrade{
			ObjectMeta: metav1.ObjectMeta{Name: "blocked-rollout", Namespace: ns},
			Spec: upgradesv1alpha1.FleetUpgradeSpec{
				Selector:      metav1.LabelSelector{MatchLabels: labels},
				TargetVersion: "1.1.0",
				Waves:         []upgradesv1alpha1.Wave{{Name: "all", Percent: 100}},
				BakeTime:      &metav1.Duration{Duration: 50 * time.Millisecond},
				HealthGate:    upgradesv1alpha1.HealthGate{MaxErrorPercent: 5},
			},
		}
		Expect(k8sClient.Create(ctx, fu)).To(Succeed())

		Eventually(func(g Gomega) {
			var got upgradesv1alpha1.FleetUpgrade
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &got)).To(Succeed())
			g.Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhasePending))
			cond := meta.FindStatusCondition(got.Status.Conditions, condPrechecksPassed)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(cond.Reason).To(Equal("PrechecksFailed"))
		}, timeout, poll).Should(Succeed())

		var gotDeploy appsv1.Deployment
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(d), &gotDeploy)).To(Succeed())
		Expect(gotDeploy.Spec.Template.Spec.Containers[0].Image).To(Equal("app:1.0.0"))

		// Heal the deployment status and bump an annotation on FleetUpgrade to trigger
		// an immediate watch reconcile instead of waiting the 30s retry interval.
		gotDeploy.Status.Replicas = 1
		gotDeploy.Status.ReadyReplicas = 1
		gotDeploy.Status.UpdatedReplicas = 1
		gotDeploy.Status.AvailableReplicas = 1
		gotDeploy.Status.ObservedGeneration = gotDeploy.Generation
		Expect(k8sClient.Status().Update(ctx, &gotDeploy)).To(Succeed())

		var gotFU upgradesv1alpha1.FleetUpgrade
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &gotFU)).To(Succeed())
		gotFU.Annotations = map[string]string{"test/retrigger": "1"}
		Expect(k8sClient.Update(ctx, &gotFU)).To(Succeed())

		Eventually(func(g Gomega) {
			var got upgradesv1alpha1.FleetUpgrade
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &got)).To(Succeed())
			g.Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseSucceeded))
		}, timeout, poll).Should(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(d), &gotDeploy)).To(Succeed())
		Expect(gotDeploy.Spec.Template.Spec.Containers[0].Image).To(Equal("app:1.1.0"))
	})

	It("should pause when spec.paused is true and resume to completion", func() {
		ns := createNamespace("int-pause")
		labels := map[string]string{"app": "int-pause"}
		for _, name := range []string{"web-a", "web-b"} {
			createReadyDeployment(ctx, ns, name, labels)
		}

		gate := &fakeGate{res: healthgate.Result{Passed: true, HasData: true, ErrorPercent: 0, Message: "error rate 0.00% within limit 5%"}}
		startTestManager(ctx, ns, gate)

		fu := &upgradesv1alpha1.FleetUpgrade{
			ObjectMeta: metav1.ObjectMeta{Name: "paused-rollout", Namespace: ns},
			Spec: upgradesv1alpha1.FleetUpgradeSpec{
				Selector:      metav1.LabelSelector{MatchLabels: labels},
				TargetVersion: "1.1.0",
				Waves:         []upgradesv1alpha1.Wave{{Name: "canary", Percent: 50}, {Name: "all", Percent: 100}},
				BakeTime:      &metav1.Duration{Duration: 50 * time.Millisecond},
				HealthGate:    upgradesv1alpha1.HealthGate{MaxErrorPercent: 5},
				Paused:        true,
			},
		}
		Expect(k8sClient.Create(ctx, fu)).To(Succeed())

		Eventually(func(g Gomega) {
			var got upgradesv1alpha1.FleetUpgrade
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &got)).To(Succeed())
			g.Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhasePaused))
			cond := meta.FindStatusCondition(got.Status.Conditions, condProgressing)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Reason).To(Equal("PausedByUser"))
		}, timeout, poll).Should(Succeed())

		for _, name := range []string{"web-a", "web-b"} {
			var d appsv1.Deployment
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &d)).To(Succeed())
			Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal("app:1.0.0"))
		}

		var gotFU upgradesv1alpha1.FleetUpgrade
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &gotFU)).To(Succeed())
		gotFU.Spec.Paused = false
		Expect(k8sClient.Update(ctx, &gotFU)).To(Succeed())

		Eventually(func(g Gomega) {
			var got upgradesv1alpha1.FleetUpgrade
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &got)).To(Succeed())
			g.Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhaseSucceeded))
		}, timeout, poll).Should(Succeed())

		for _, name := range []string{"web-a", "web-b"} {
			var d appsv1.Deployment
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &d)).To(Succeed())
			Expect(d.Spec.Template.Spec.Containers[0].Image).To(Equal("app:1.1.0"))
		}
	})

	It("should stay paused on HealthGateFailed under Manual policy even when spec.paused is false", func() {
		ns := createNamespace("int-manual")
		labels := map[string]string{"app": "int-manual"}
		for _, name := range []string{"web-a", "web-b"} {
			createReadyDeployment(ctx, ns, name, labels)
		}

		gate := &fakeGate{res: healthgate.Result{Passed: false, HasData: true, ErrorPercent: 30, Message: "error rate 30.00% exceeds limit 5%"}}
		startTestManager(ctx, ns, gate)

		fu := &upgradesv1alpha1.FleetUpgrade{
			ObjectMeta: metav1.ObjectMeta{Name: "manual-rollout", Namespace: ns},
			Spec: upgradesv1alpha1.FleetUpgradeSpec{
				Selector:       metav1.LabelSelector{MatchLabels: labels},
				TargetVersion:  "1.1.0",
				Waves:          []upgradesv1alpha1.Wave{{Name: "canary", Percent: 50}, {Name: "all", Percent: 100}},
				BakeTime:       &metav1.Duration{Duration: 50 * time.Millisecond},
				HealthGate:     upgradesv1alpha1.HealthGate{MaxErrorPercent: 5},
				RollbackPolicy: upgradesv1alpha1.RollbackPolicyManual,
			},
		}
		Expect(k8sClient.Create(ctx, fu)).To(Succeed())

		Eventually(func(g Gomega) {
			var got upgradesv1alpha1.FleetUpgrade
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &got)).To(Succeed())
			g.Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhasePaused))
			g.Expect(meta.IsStatusConditionFalse(got.Status.Conditions, condHealthGatePassed)).To(BeTrue())
			cond := meta.FindStatusCondition(got.Status.Conditions, condProgressing)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Reason).To(Equal(reasonHealthGateFailed))
			g.Expect(got.Status.PreviousImages).To(Equal(map[string]string{"Deployment/web-a": "app:1.0.0"}))
		}, timeout, poll).Should(Succeed())

		// Trigger a reconcile with spec.paused=false; Manual gate pause must remain intact.
		var gotFU upgradesv1alpha1.FleetUpgrade
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &gotFU)).To(Succeed())
		gotFU.Annotations = map[string]string{"test/retrigger": "1"}
		Expect(k8sClient.Update(ctx, &gotFU)).To(Succeed())

		Consistently(func(g Gomega) {
			var got upgradesv1alpha1.FleetUpgrade
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(fu), &got)).To(Succeed())
			g.Expect(got.Status.Phase).To(Equal(upgradesv1alpha1.PhasePaused))
			cond := meta.FindStatusCondition(got.Status.Conditions, condProgressing)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Reason).To(Equal(reasonHealthGateFailed))
		}, 500*time.Millisecond, poll).Should(Succeed())

		var dA, dB appsv1.Deployment
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "web-a"}, &dA)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "web-b"}, &dB)).To(Succeed())
		Expect(dA.Spec.Template.Spec.Containers[0].Image).To(Equal("app:1.1.0"))
		Expect(dB.Spec.Template.Spec.Containers[0].Image).To(Equal("app:1.0.0"))
	})
})
