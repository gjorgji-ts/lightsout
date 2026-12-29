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
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/gjorgji-ts/lightsout/internal/constants"
	"github.com/gjorgji-ts/lightsout/test/utils"
)

// wiremockImage is the receiver of the last call. WireMock keeps a journal of every
// request, and its admin API serves that journal for the assertions. Not the -alpine
// tag: it has no arm64 image.
const wiremockImage = "wiremock/wiremock:3.13.3"

var _ = Describe("Last call", Ordered, func() {
	const (
		scheduleNamespace = "lightsout-system"
		testNamespace     = "test-lastcall"
		scheduleName      = "test-lastcall"
	)

	BeforeAll(func() {
		createNamespaceWithLabels(testNamespace, nil)
		createDeployment(testNamespace, "web-app", 1)
		deployWiremock(testNamespace)
	})

	AfterAll(func() {
		_, _ = utils.Run(exec.Command("kubectl", "delete", "lightsoutnamespaceschedule", scheduleName, "-n", testNamespace, "--ignore-not-found"))
		_, _ = utils.Run(exec.Command("kubectl", "delete", "secret", "lastcall-shared", "-n", scheduleNamespace, "--ignore-not-found"))
		deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, testNamespace)
	})

	It("should send the last call, then scale down on time", func() {
		downscale := applyLastCallSchedule(scheduleName, scheduleNamespace, testNamespace, "lastcall-ok")

		By("waiting for WireMock to record the notice")
		Eventually(func(g Gomega) {
			bodies := wiremockBodies(g, testNamespace, "/lastcall")
			g.Expect(bodies).To(HaveLen(1))
			var notice struct {
				Schedule      string   `json:"schedule"`
				Namespaces    []string `json:"namespaces"`
				DownscaleTime string   `json:"downscaleTime"`
				Command       string   `json:"command"`
			}
			g.Expect(json.Unmarshal([]byte(bodies[0]), &notice)).To(Succeed())
			g.Expect(notice.Schedule).To(Equal(scheduleName))
			g.Expect(notice.Namespaces).To(Equal([]string{testNamespace}))
			g.Expect(notice.DownscaleTime).To(Equal(downscale.Format(time.RFC3339)))
			g.Expect(notice.Command).To(ContainSubstring(constants.LightsOnUntilAnnotation))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.lastCall.result}")).To(Equal("Sent"))
		}, time.Minute, 2*time.Second).Should(Succeed())

		By("checking web-app runs until the downscale")
		Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("1"))

		By("waiting for web-app to scale down at the downscale time")
		Eventually(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("0"))
		}, 3*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("should scale down on time when the receiver fails", func() {
		applyLastCallSchedule(scheduleName, scheduleNamespace, testNamespace, "lastcall-fail")

		By("waiting for the failed last call")
		Eventually(func(g Gomega) {
			g.Expect(wiremockBodies(g, testNamespace, "/fail")).To(HaveLen(1))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.lastCall.result}")).To(Equal("Failed"))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.lastCall.message}")).To(ContainSubstring("500"))
		}, 2*time.Minute, 2*time.Second).Should(Succeed())

		By("waiting for web-app to scale down at the downscale time")
		Eventually(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("0"))
		}, 3*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("should let a namespace schedule use a Secret in the operator namespace", func() {
		By("removing the cluster schedule, so the namespace schedule owns the namespace")
		_, err := utils.Run(exec.Command("kubectl", "delete", "lightsoutschedule", scheduleName, "-n", scheduleNamespace))
		Expect(err).NotTo(HaveOccurred())

		By("applying a LightsOutNamespaceSchedule that names the shared Secret in " + scheduleNamespace)
		downscale := time.Now().UTC().Truncate(time.Second).Add(90 * time.Second)
		applyAlwaysOnManifest(fmt.Sprintf(`
apiVersion: v1
kind: Secret
metadata:
  name: lastcall-shared
  namespace: %[1]s
stringData:
  address: http://wiremock.%[2]s.svc:8080/shared
---
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutNamespaceSchedule
metadata:
  name: %[3]s
  namespace: %[2]s
spec:
  upscale: "1 0 31 12 *"
  downscale: "0 0 31 12 *"
  timezone: "UTC"
  lightsOff:
    - name: soon
      from: %[4]q
      to: %[5]q
  lastCall:
    before: 5m
    webhook:
      secretRef:
        name: lastcall-shared
        namespace: %[1]s
`, scheduleNamespace, testNamespace, scheduleName,
			downscale.Format(constants.DateRangeLayout), downscale.Add(24*time.Hour).Format(constants.DateRangeLayout)), "lastcall-shared")

		By("waiting for WireMock to record the notice from the shared Secret")
		Eventually(func(g Gomega) {
			g.Expect(wiremockBodies(g, testNamespace, "/shared")).To(HaveLen(1))
			output, err := utils.Run(exec.Command("kubectl", "get", "lightsoutnamespaceschedule", scheduleName, "-n", testNamespace,
				"-o", "jsonpath={.status.lastCall.result}"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(output).To(Equal("Sent"))
		}, time.Minute, 2*time.Second).Should(Succeed())
	})
})

// applyLastCallSchedule applies a LightsOutSchedule that is up all year, with a
// lightsOff range from 90 seconds from now. The range start is the next downscale.
// A 5m lastCall window is therefore open at once. It returns the downscale time.
func applyLastCallSchedule(name, namespace, target, secret string) time.Time {
	downscale := time.Now().UTC().Truncate(time.Second).Add(90 * time.Second)
	By(fmt.Sprintf("applying LightsOutSchedule %s with a downscale at %s", name, downscale.Format(time.RFC3339)))
	applyAlwaysOnManifest(fmt.Sprintf(`
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutSchedule
metadata:
  name: %s
  namespace: %s
spec:
  upscale: "1 0 31 12 *"
  downscale: "0 0 31 12 *"
  timezone: "UTC"
  namespaces:
    - %s
  lightsOff:
    - name: soon
      from: %q
      to: %q
  lastCall:
    before: 5m
    webhook:
      secretRef:
        name: %s
        namespace: %s
`, name, namespace, target,
		downscale.Format(constants.DateRangeLayout), downscale.Add(24*time.Hour).Format(constants.DateRangeLayout),
		secret, target), name)
	return downscale
}

// deployWiremock runs WireMock in namespace with three stubs: POST /lastcall and POST
// /shared answer 200, and POST /fail answers 500. It also creates the Secrets for
// /lastcall and /fail. The shared-Secret spec creates its own.
func deployWiremock(namespace string) {
	By("deploying WireMock as the last call receiver")
	address := fmt.Sprintf("http://wiremock.%s.svc:8080", namespace)
	applyAlwaysOnManifest(fmt.Sprintf(`
apiVersion: v1
kind: ConfigMap
metadata:
  name: wiremock-mappings
  namespace: %[1]s
data:
  ok.json: |
    {"request": {"method": "POST", "url": "/lastcall"}, "response": {"status": 200}}
  fail.json: |
    {"request": {"method": "POST", "url": "/fail"}, "response": {"status": 500}}
  shared.json: |
    {"request": {"method": "POST", "url": "/shared"}, "response": {"status": 200}}
---
apiVersion: v1
kind: Secret
metadata:
  name: lastcall-ok
  namespace: %[1]s
stringData:
  address: %[2]s/lastcall
---
apiVersion: v1
kind: Secret
metadata:
  name: lastcall-fail
  namespace: %[1]s
stringData:
  address: %[2]s/fail
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: wiremock
  namespace: %[1]s
  annotations:
    # The schedule targets this namespace. WireMock must stay up through the downscale.
    %[4]s: "true"
spec:
  replicas: 1
  selector:
    matchLabels:
      app: wiremock
  template:
    metadata:
      labels:
        app: wiremock
    spec:
      containers:
      - name: wiremock
        image: %[3]s
        ports:
        - containerPort: 8080
        readinessProbe:
          httpGet:
            path: /__admin/health
            port: 8080
        volumeMounts:
        - name: mappings
          mountPath: /home/wiremock/mappings
      volumes:
      - name: mappings
        configMap:
          name: wiremock-mappings
---
apiVersion: v1
kind: Service
metadata:
  name: wiremock
  namespace: %[1]s
spec:
  selector:
    app: wiremock
  ports:
  - port: 8080
`, namespace, address, wiremockImage, constants.AlwaysOnAnnotation), "wiremock")

	Eventually(func(g Gomega) {
		output, err := utils.Run(exec.Command("kubectl", "get", "deployment", "wiremock", "-n", namespace,
			"-o", "jsonpath={.status.availableReplicas}"))
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(output).To(Equal("1"))
	}, 3*time.Minute, 5*time.Second).Should(Succeed())
}

// wiremockBodies returns the bodies of the requests WireMock received on url. It
// reads the journal through the API server's service proxy, so the spec needs no port-forward.
func wiremockBodies(g Gomega, namespace, url string) []string {
	output, err := utils.Run(exec.Command("kubectl", "get", "--raw",
		fmt.Sprintf("/api/v1/namespaces/%s/services/wiremock:8080/proxy/__admin/requests", namespace)))
	g.Expect(err).NotTo(HaveOccurred())
	var journal struct {
		Requests []struct {
			Request struct {
				URL  string `json:"url"`
				Body string `json:"body"`
			} `json:"request"`
		} `json:"requests"`
	}
	g.Expect(json.Unmarshal([]byte(strings.TrimSpace(output)), &journal)).To(Succeed())
	var bodies []string
	for _, r := range journal.Requests {
		if r.Request.URL == url {
			bodies = append(bodies, r.Request.Body)
		}
	}
	return bodies
}
