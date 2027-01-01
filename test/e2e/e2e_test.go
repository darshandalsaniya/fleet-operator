//go:build e2e
// +build e2e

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

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"fleet-operator/test/utils"
)

// namespace where the project is deployed in
const namespace = "fleet-operator-system"

// promStubNamespace hosts the lightweight Prometheus HTTP stub for e2e health gates.
const promStubNamespace = "e2e-workloads"

const (
	goodNamespace = "e2e-good"
	badNamespace  = "e2e-bad"

	demoBaseImage = "registry.k8s.io/pause:3.10"
	demoImageV100 = "fleet-e2e-demo:1.0.0"
	demoImageV110 = "fleet-e2e-demo:1.1.0"
	demoImageV111 = "fleet-e2e-demo:1.1.1"
	promStubImage = "public.ecr.aws/docker/library/python:3.12-alpine"
)

// serviceAccountName created for the project
const serviceAccountName = "fleet-operator-controller-manager"

// metricsServiceName is the name of the metrics service of the project
const metricsServiceName = "fleet-operator-controller-manager-metrics-service"

// metricsRoleBindingName is the name of the RBAC that will be created to allow get the metrics data
const metricsRoleBindingName = "fleet-operator-metrics-binding"

var _ = Describe("Manager", Ordered, func() {
	var controllerPodName string

	// Before running the tests, set up the environment by creating the namespace,
	// enforce the restricted security policy to the namespace, installing CRDs,
	// and deploying the controller.
	BeforeAll(func() {
		By("creating manager namespace")
		cmd := exec.Command("kubectl", "create", "ns", namespace)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to create namespace")

		By("labeling the namespace to enforce the restricted security policy")
		cmd = exec.Command("kubectl", "label", "--overwrite", "ns", namespace,
			"pod-security.kubernetes.io/enforce=restricted")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to label namespace with restricted policy")

		By("installing CRDs")
		cmd = exec.Command("make", "install")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to install CRDs")

		By("deploying the controller-manager")
		cmd = exec.Command("make", "deploy", fmt.Sprintf("IMG=%s", managerImage))
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to deploy the controller-manager")

		By("preparing demo workload images and loading them into Kind")
		cmd = exec.Command("docker", "pull", demoBaseImage)
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to pull base demo image")
		for _, tag := range []string{demoImageV100, demoImageV110, demoImageV111} {
			cmd = exec.Command("docker", "tag", demoBaseImage, tag)
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to tag demo image "+tag)
			Expect(utils.LoadImageToKindClusterWithName(tag)).To(Succeed(), "Failed to load "+tag+" into Kind")
		}

		By("deploying the Prometheus stub for health-gate checks")
		Expect(deployPromStub()).To(Succeed(), "Failed to deploy Prometheus stub")

		By("configuring the controller-manager with --prometheus-url")
		patch := fmt.Sprintf(`[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--prometheus-url=http://prom-stub.%s.svc.cluster.local:9090"}]`, promStubNamespace)
		cmd = exec.Command("kubectl", "patch", "deployment", "fleet-operator-controller-manager",
			"-n", namespace, "--type=json", "-p", patch)
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to patch controller-manager with --prometheus-url")

		cmd = exec.Command("kubectl", "rollout", "status", "deployment/fleet-operator-controller-manager",
			"-n", namespace, "--timeout=3m")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Controller-manager rollout did not complete after patching")
	})

	// After all tests have been executed, clean up by undeploying the controller, uninstalling CRDs,
	// and deleting the namespace.
	AfterAll(func() {
		By("removing e2e workload namespaces")
		for _, ns := range []string{goodNamespace, badNamespace, promStubNamespace} {
			cmd := exec.Command("kubectl", "delete", "ns", ns, "--ignore-not-found")
			_, _ = utils.Run(cmd)
		}

		By("cleaning up the curl pod for metrics")
		cmd := exec.Command("kubectl", "delete", "pod", "curl-metrics", "-n", namespace)
		_, _ = utils.Run(cmd)

		By("undeploying the controller-manager")
		cmd = exec.Command("make", "undeploy")
		_, _ = utils.Run(cmd)

		By("uninstalling CRDs")
		cmd = exec.Command("make", "uninstall")
		_, _ = utils.Run(cmd)

		By("removing manager namespace")
		cmd = exec.Command("kubectl", "delete", "ns", namespace)
		_, _ = utils.Run(cmd)
	})

	// After each test, check for failures and collect logs, events,
	// and pod descriptions for debugging.
	AfterEach(func() {
		specReport := CurrentSpecReport()
		if specReport.Failed() {
			By("Fetching controller manager pod logs")
			cmd := exec.Command("kubectl", "logs", controllerPodName, "-n", namespace)
			controllerLogs, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Controller logs:\n %s", controllerLogs)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get Controller logs: %s", err)
			}

			By("Fetching Kubernetes events")
			cmd = exec.Command("kubectl", "get", "events", "-n", namespace, "--sort-by=.lastTimestamp")
			eventsOutput, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Kubernetes events:\n%s", eventsOutput)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get Kubernetes events: %s", err)
			}

			By("Fetching curl-metrics logs")
			cmd = exec.Command("kubectl", "logs", "curl-metrics", "-n", namespace)
			metricsOutput, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Metrics logs:\n %s", metricsOutput)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get curl-metrics logs: %s", err)
			}

			By("Fetching controller manager pod description")
			cmd = exec.Command("kubectl", "describe", "pod", controllerPodName, "-n", namespace)
			podDescription, err := utils.Run(cmd)
			if err == nil {
				fmt.Println("Pod description:\n", podDescription)
			} else {
				fmt.Println("Failed to describe controller pod")
			}
		}
	})

	SetDefaultEventuallyTimeout(2 * time.Minute)
	SetDefaultEventuallyPollingInterval(time.Second)

	Context("Manager", func() {
		It("should run successfully", func() {
			By("validating that the controller-manager pod is running as expected")
			verifyControllerUp := func(g Gomega) {
				By("getting the name of the controller-manager pod")
				cmd := exec.Command("kubectl", "get",
					"pods", "-l", "control-plane=controller-manager",
					"-o", "go-template={{ range .items }}"+
						"{{ if not .metadata.deletionTimestamp }}"+
						"{{ .metadata.name }}"+
						"{{ \"\\n\" }}{{ end }}{{ end }}",
					"-n", namespace,
				)

				podOutput, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred(), "Failed to retrieve controller-manager pod information")
				podNames := utils.GetNonEmptyLines(podOutput)
				g.Expect(podNames).To(HaveLen(1), "expected 1 controller pod running")
				controllerPodName = podNames[0]
				g.Expect(controllerPodName).To(ContainSubstring("controller-manager"))

				By("validating the pod's status")
				cmd = exec.Command("kubectl", "get",
					"pods", controllerPodName, "-o", "jsonpath={.status.phase}",
					"-n", namespace,
				)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("Running"), "Incorrect controller-manager pod status")
			}
			Eventually(verifyControllerUp).Should(Succeed())
		})

		It("should ensure the metrics endpoint is serving metrics", func() {
			By("creating a ClusterRoleBinding for the service account to allow access to metrics")
			cmd := exec.Command("kubectl", "create", "clusterrolebinding", metricsRoleBindingName,
				"--clusterrole=fleet-operator-metrics-reader",
				fmt.Sprintf("--serviceaccount=%s:%s", namespace, serviceAccountName),
			)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create ClusterRoleBinding")

			By("validating that the metrics service is available")
			cmd = exec.Command("kubectl", "get", "service", metricsServiceName, "-n", namespace)
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Metrics service should exist")

			By("getting the service account token")
			token, err := serviceAccountToken()
			Expect(err).NotTo(HaveOccurred())
			Expect(token).NotTo(BeEmpty())

			By("ensuring the controller pod is ready")
			verifyControllerPodReady := func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "pod", controllerPodName, "-n", namespace,
					"-o", "jsonpath={.status.conditions[?(@.type=='Ready')].status}")
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("True"), "Controller pod not ready")
			}
			Eventually(verifyControllerPodReady, 3*time.Minute, time.Second).Should(Succeed())

			By("verifying that the controller manager is serving the metrics server")
			verifyMetricsServerStarted := func(g Gomega) {
				cmd := exec.Command("kubectl", "logs", controllerPodName, "-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(ContainSubstring("Serving metrics server"),
					"Metrics server not yet started")
			}
			Eventually(verifyMetricsServerStarted, 3*time.Minute, time.Second).Should(Succeed())

			// +kubebuilder:scaffold:e2e-metrics-webhooks-readiness

			By("creating the curl-metrics pod to access the metrics endpoint")
			cmd = exec.Command("kubectl", "run", "curl-metrics", "--restart=Never",
				"--namespace", namespace,
				"--image=curlimages/curl:latest",
				"--overrides",
				fmt.Sprintf(`{
					"spec": {
						"containers": [{
							"name": "curl",
							"image": "curlimages/curl:latest",
							"command": ["/bin/sh", "-c"],
							"args": [
								"for i in $(seq 1 30); do curl -v -k -H 'Authorization: Bearer %s' https://%s.%s.svc.cluster.local:8443/metrics && exit 0 || sleep 2; done; exit 1"
							],
							"securityContext": {
								"readOnlyRootFilesystem": true,
								"allowPrivilegeEscalation": false,
								"capabilities": {
									"drop": ["ALL"]
								},
								"runAsNonRoot": true,
								"runAsUser": 1000,
								"seccompProfile": {
									"type": "RuntimeDefault"
								}
							}
						}],
						"serviceAccountName": "%s"
					}
				}`, token, metricsServiceName, namespace, serviceAccountName))
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create curl-metrics pod")

			By("waiting for the curl-metrics pod to complete.")
			verifyCurlUp := func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "pods", "curl-metrics",
					"-o", "jsonpath={.status.phase}",
					"-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("Succeeded"), "curl pod in wrong status")
			}
			Eventually(verifyCurlUp, 5*time.Minute).Should(Succeed())

			By("getting the metrics by checking curl-metrics logs")
			verifyMetricsAvailable := func(g Gomega) {
				metricsOutput, err := getMetricsOutput()
				g.Expect(err).NotTo(HaveOccurred(), "Failed to retrieve logs from curl pod")
				g.Expect(metricsOutput).NotTo(BeEmpty())
				g.Expect(metricsOutput).To(ContainSubstring("< HTTP/1.1 200 OK"))
			}
			Eventually(verifyMetricsAvailable, 2*time.Minute).Should(Succeed())
		})

		// +kubebuilder:scaffold:e2e-webhooks-checks

		It("should complete a healthy staged rollout end-to-end", func() {
			Expect(applyWorkloadFixtures(goodNamespace, "good-app")).To(Succeed())

			By("applying a FleetUpgrade targeting healthy version 1.1.0")
			fuManifest := fmt.Sprintf(`
apiVersion: upgrades.example.com/v1alpha1
kind: FleetUpgrade
metadata:
  name: good-rollout
  namespace: %s
spec:
  targetVersion: "1.1.0"
  selector:
    matchLabels:
      app: good-app
  waves:
    - name: canary
      percent: 50
    - name: all
      percent: 100
  bakeTime: 2s
  healthGate:
    maxErrorPercent: 5
  rollbackPolicy: Auto
`, goodNamespace)
			Expect(kubectlApplyYAML(fuManifest)).To(Succeed())

			By("waiting for FleetUpgrade to reach Succeeded")
			Eventually(func(g Gomega) {
				phase, err := utils.Run(exec.Command("kubectl", "get", "fleetupgrade", "good-rollout",
					"-n", goodNamespace, "-o", "jsonpath={.status.phase}"))
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(phase).To(Equal("Succeeded"))
			}, 3*time.Minute, 2*time.Second).Should(Succeed())

			By("verifying both deployments run fleet-e2e-demo:1.1.0")
			for _, name := range []string{"web-a", "web-b"} {
				img, err := utils.Run(exec.Command("kubectl", "get", "deployment", name,
					"-n", goodNamespace, "-o", "jsonpath={.spec.template.spec.containers[0].image}"))
				Expect(err).NotTo(HaveOccurred())
				Expect(img).To(Equal(demoImageV110))
			}
		})

		It("should automatically roll back a failing rollout end-to-end", func() {
			Expect(applyWorkloadFixtures(badNamespace, "bad-app")).To(Succeed())

			By("applying a FleetUpgrade targeting unhealthy version 1.1.1")
			fuManifest := fmt.Sprintf(`
apiVersion: upgrades.example.com/v1alpha1
kind: FleetUpgrade
metadata:
  name: bad-rollout
  namespace: %s
spec:
  targetVersion: "1.1.1"
  selector:
    matchLabels:
      app: bad-app
  waves:
    - name: canary
      percent: 50
    - name: all
      percent: 100
  bakeTime: 2s
  healthGate:
    maxErrorPercent: 5
  rollbackPolicy: Auto
`, badNamespace)
			Expect(kubectlApplyYAML(fuManifest)).To(Succeed())

			By("waiting for FleetUpgrade to roll back and reach Failed (RolledBack)")
			Eventually(func(g Gomega) {
				phase, err := utils.Run(exec.Command("kubectl", "get", "fleetupgrade", "bad-rollout",
					"-n", badNamespace, "-o", "jsonpath={.status.phase}"))
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(phase).To(Equal("Failed"))
				reason, err := utils.Run(exec.Command("kubectl", "get", "fleetupgrade", "bad-rollout",
					"-n", badNamespace, "-o", `jsonpath={.status.conditions[?(@.type=='Progressing')].reason}`))
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(reason).To(Equal("RolledBack"))
			}, 3*time.Minute, 2*time.Second).Should(Succeed())

			By("verifying previousImages was recorded and both deployments are back on 1.0.0")
			prevImg, err := utils.Run(exec.Command("kubectl", "get", "fleetupgrade", "bad-rollout",
				"-n", badNamespace, "-o", `go-template={{ index .status.previousImages "Deployment/web-a" }}`))
			Expect(err).NotTo(HaveOccurred())
			Expect(prevImg).To(Equal(demoImageV100))

			for _, name := range []string{"web-a", "web-b"} {
				img, err := utils.Run(exec.Command("kubectl", "get", "deployment", name,
					"-n", badNamespace, "-o", "jsonpath={.spec.template.spec.containers[0].image}"))
				Expect(err).NotTo(HaveOccurred())
				Expect(img).To(Equal(demoImageV100))
			}
		})
	})
})

func kubectlApplyYAML(manifest string) error {
	f, err := os.CreateTemp("", "fleet-e2e-*.yaml")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.WriteString(manifest); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_, err = utils.Run(exec.Command("kubectl", "apply", "-f", f.Name()))
	return err
}

func deployPromStub() error {
	manifest := fmt.Sprintf(`
apiVersion: v1
kind: Namespace
metadata:
  name: %s
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: prom-stub
  namespace: %s
spec:
  replicas: 1
  selector:
    matchLabels:
      app: prom-stub
  template:
    metadata:
      labels:
        app: prom-stub
    spec:
      containers:
      - name: stub
        image: %s
        ports:
        - containerPort: 9090
        command: ["python3", "-c"]
        args:
        - |
          import http.server, json, urllib.parse
          class H(http.server.BaseHTTPRequestHandler):
              def do_GET(self):
                  q = urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query).get("query", [""])[0]
                  if 'version="1.1.0"' in q:
                      res = [{"value": [1700000000, "0"]}]
                  elif 'version="1.1.1"' in q:
                      res = [{"value": [1700000000, "30"]}]
                  else:
                      res = []
                  body = json.dumps({"status": "success", "data": {"resultType": "vector", "result": res}}).encode()
                  self.send_response(200)
                  self.send_header("Content-Type", "application/json")
                  self.end_headers()
                  self.wfile.write(body)
              def log_message(self, *args):
                  pass
          http.server.HTTPServer(("0.0.0.0", 9090), H).serve_forever()
---
apiVersion: v1
kind: Service
metadata:
  name: prom-stub
  namespace: %s
spec:
  selector:
    app: prom-stub
  ports:
  - port: 9090
    targetPort: 9090
`, promStubNamespace, promStubNamespace, promStubImage, promStubNamespace)
	if err := kubectlApplyYAML(manifest); err != nil {
		return err
	}
	_, err := utils.Run(exec.Command("kubectl", "rollout", "status", "deployment/prom-stub",
		"-n", promStubNamespace, "--timeout=3m"))
	return err
}

func applyWorkloadFixtures(ns, appLabel string) error {
	manifest := fmt.Sprintf(`
apiVersion: v1
kind: Namespace
metadata:
  name: %s
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web-a
  namespace: %s
  labels:
    app: %s
spec:
  replicas: 1
  selector:
    matchLabels:
      app: %s
      unit: web-a
  template:
    metadata:
      labels:
        app: %s
        unit: web-a
    spec:
      containers:
      - name: app
        image: %s
        imagePullPolicy: IfNotPresent
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web-b
  namespace: %s
  labels:
    app: %s
spec:
  replicas: 1
  selector:
    matchLabels:
      app: %s
      unit: web-b
  template:
    metadata:
      labels:
        app: %s
        unit: web-b
    spec:
      containers:
      - name: app
        image: %s
        imagePullPolicy: IfNotPresent
`, ns, ns, appLabel, appLabel, appLabel, demoImageV100,
		ns, appLabel, appLabel, appLabel, demoImageV100)
	if err := kubectlApplyYAML(manifest); err != nil {
		return err
	}
	for _, name := range []string{"web-a", "web-b"} {
		if _, err := utils.Run(exec.Command("kubectl", "rollout", "status", "deployment/"+name,
			"-n", ns, "--timeout=2m")); err != nil {
			return err
		}
	}
	return nil
}

// serviceAccountToken returns a token for the specified service account in the given namespace.
// It uses the Kubernetes TokenRequest API to generate a token by directly sending a request
// and parsing the resulting token from the API response.
func serviceAccountToken() (string, error) {
	const tokenRequestRawString = `{
		"apiVersion": "authentication.k8s.io/v1",
		"kind": "TokenRequest"
	}`

	By("creating temporary file to store the token request")
	secretName := fmt.Sprintf("%s-token-request", serviceAccountName)
	tokenRequestFile := filepath.Join("/tmp", secretName)
	err := os.WriteFile(tokenRequestFile, []byte(tokenRequestRawString), os.FileMode(0o644))
	if err != nil {
		return "", err
	}

	var out string
	verifyTokenCreation := func(g Gomega) {
		By("executing kubectl command to create the token")
		cmd := exec.Command("kubectl", "create", "--raw", fmt.Sprintf(
			"/api/v1/namespaces/%s/serviceaccounts/%s/token",
			namespace,
			serviceAccountName,
		), "-f", tokenRequestFile)

		output, err := cmd.CombinedOutput()
		g.Expect(err).NotTo(HaveOccurred())

		By("parsing the JSON output to extract the token")
		var token tokenRequest
		err = json.Unmarshal(output, &token)
		g.Expect(err).NotTo(HaveOccurred())

		out = token.Status.Token
	}
	Eventually(verifyTokenCreation).Should(Succeed())

	return out, err
}

// getMetricsOutput retrieves and returns the logs from the curl pod used to access the metrics endpoint.
func getMetricsOutput() (string, error) {
	By("getting the curl-metrics logs")
	cmd := exec.Command("kubectl", "logs", "curl-metrics", "-n", namespace)
	return utils.Run(cmd)
}

// tokenRequest is a simplified representation of the Kubernetes TokenRequest API response,
// containing only the token field that we need to extract.
type tokenRequest struct {
	Status struct {
		Token string `json:"token"`
	} `json:"status"`
}
