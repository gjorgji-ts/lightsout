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
	"fmt"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/gjorgji-ts/lightsout/test/utils"
)

const (
	lightsOnUntilKey  = "lightsout.techsupport.mk/lights-on-until"
	lightsOffUntilKey = "lightsout.techsupport.mk/lights-off-until"
)

// overridesJSONPath prints each status.overrides entry as "kind namespace name mode".
// A Namespace entry has an empty namespace field.
const overridesJSONPath = `{range .status.overrides[*]}{.kind} {.namespace} {.name} {.mode}{end}`

// holdUntil returns an RFC3339 time d from now.
func holdUntil(d time.Duration) string {
	return time.Now().UTC().Add(d).Format(time.RFC3339)
}

var _ = Describe("Lights-on and lights-off holds", Ordered, func() {
	const scheduleNamespace = "lightsout-system"

	Context("Workload lights-on-until", func() {
		const (
			testNamespace = "test-hold-workload"
			scheduleName  = "test-hold-workload"
		)

		BeforeAll(func() {
			createNamespaceWithLabels(testNamespace, nil)
			createDeployment(testNamespace, "worker", 2)
		})

		AfterAll(func() {
			deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, testNamespace)
		})

		It("should wake a workload at once and scale it down again when the hold ends", func() {
			applyClusterSchedule(scheduleName, scheduleNamespace, "UTC", testNamespace)

			By("waiting for worker to be scaled down")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(testNamespace, "worker")).To(Equal("0"))
			}, 2*time.Minute, 5*time.Second).Should(Succeed())

			// No spec change follows. The watch on override annotations must start the reconcile.
			By("holding worker on for 90 seconds")
			annotate("deployment", testNamespace, "worker", lightsOnUntilKey+"="+holdUntil(90*time.Second))

			By("waiting for worker to wake")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(testNamespace, "worker")).To(Equal("2"))
			}, time.Minute, 2*time.Second).Should(Succeed())

			By("verifying status.overrides lists worker")
			Eventually(func(g Gomega) {
				g.Expect(getScheduleField(scheduleNamespace, scheduleName, overridesJSONPath)).
					To(Equal(fmt.Sprintf("Deployment %s worker LightsOn", testNamespace)))
			}, 30*time.Second, 5*time.Second).Should(Succeed())

			By("waiting for the hold to end and worker to go down again")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(testNamespace, "worker")).To(Equal("0"))
			}, 3*time.Minute, 5*time.Second).Should(Succeed())
			Eventually(func(g Gomega) {
				g.Expect(getScheduleField(scheduleNamespace, scheduleName, overridesJSONPath)).To(BeEmpty())
			}, 30*time.Second, 5*time.Second).Should(Succeed())
		})
	})

	Context("Namespace lights-on-until in a cluster schedule", func() {
		const (
			heldNamespace  = "test-hold-ns-dev"
			otherNamespace = "test-hold-ns-qa"
			scheduleName   = "test-hold-namespace"
		)

		BeforeAll(func() {
			createNamespaceWithLabels(heldNamespace, nil)
			createNamespaceWithLabels(otherNamespace, nil)
			createDeployment(heldNamespace, "dev-app", 2)
			createDeployment(otherNamespace, "qa-app", 2)
		})

		AfterAll(func() {
			deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, heldNamespace, otherNamespace)
		})

		It("should wake only the held namespace and follow the schedule when the hold goes", func() {
			applyClusterSchedule(scheduleName, scheduleNamespace, "UTC", heldNamespace, otherNamespace)

			By("waiting for both namespaces to be scaled down")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(heldNamespace, "dev-app")).To(Equal("0"))
				g.Expect(getDeploymentReplicas(otherNamespace, "qa-app")).To(Equal("0"))
			}, 2*time.Minute, 5*time.Second).Should(Succeed())

			By("holding the namespace on for an hour")
			annotate("ns", "", heldNamespace, lightsOnUntilKey+"="+holdUntil(time.Hour))

			By("waiting for dev-app to wake while qa-app stays down")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(heldNamespace, "dev-app")).To(Equal("2"))
			}, time.Minute, 2*time.Second).Should(Succeed())
			Expect(getDeploymentReplicas(otherNamespace, "qa-app")).To(Equal("0"))
			Eventually(func(g Gomega) {
				g.Expect(getScheduleField(scheduleNamespace, scheduleName, overridesJSONPath)).
					To(Equal(fmt.Sprintf("Namespace  %s LightsOn", heldNamespace)))
			}, 30*time.Second, 5*time.Second).Should(Succeed())

			By("removing the hold")
			_, err := utils.Run(exec.Command("kubectl", "annotate", "ns", heldNamespace, lightsOnUntilKey+"-"))
			Expect(err).NotTo(HaveOccurred())

			By("waiting for dev-app to go down again")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(heldNamespace, "dev-app")).To(Equal("0"))
			}, time.Minute, 2*time.Second).Should(Succeed())
		})
	})

	Context("Namespace lights-off-until with a namespace schedule", func() {
		const (
			testNamespace = "test-hold-off-ns-schedule"
			scheduleName  = "test-hold-off-ns-schedule"
		)

		BeforeAll(func() {
			createNamespaceWithLabels(testNamespace, nil)
			createDeployment(testNamespace, "team-app", 2)
		})

		AfterAll(func() {
			deleteAll("lightsoutnamespaceschedule", scheduleName, testNamespace, testNamespace)
		})

		It("should scale the namespace down during the up period", func() {
			// The crons are swapped against applyClusterSchedule, so the schedule is up all year.
			applyAlwaysOnManifest(fmt.Sprintf(`
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutNamespaceSchedule
metadata:
  name: %s
  namespace: %s
spec:
  upscale: "1 0 31 12 *"
  downscale: "0 0 31 12 *"
  timezone: "UTC"
`, scheduleName, testNamespace), scheduleName)

			By("waiting for the schedule to report Up")
			Eventually(func(g Gomega) {
				g.Expect(getNamespaceScheduleField(testNamespace, scheduleName, "{.status.state}")).To(Equal("Up"))
			}, 2*time.Minute, 5*time.Second).Should(Succeed())

			By("holding the namespace off for an hour")
			annotate("ns", "", testNamespace, lightsOffUntilKey+"="+holdUntil(time.Hour))

			By("waiting for team-app to be scaled down")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(testNamespace, "team-app")).To(Equal("0"))
			}, time.Minute, 2*time.Second).Should(Succeed())
			Eventually(func(g Gomega) {
				g.Expect(getNamespaceScheduleField(testNamespace, scheduleName, overridesJSONPath)).
					To(Equal(fmt.Sprintf("Namespace  %s LightsOff", testNamespace)))
				g.Expect(getNamespaceScheduleField(testNamespace, scheduleName, "{.status.state}")).To(Equal("Up"))
			}, 30*time.Second, 5*time.Second).Should(Succeed())
		})
	})
})
