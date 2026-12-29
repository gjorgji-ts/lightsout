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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Rehearsal", Ordered, func() {
	const (
		scheduleNamespace = "lightsout-system"
		testNamespace     = "test-rehearsal"
		scheduleName      = "test-rehearsal"
	)

	BeforeAll(func() {
		createNamespaceWithLabels(testNamespace, nil)
		createDeployment(testNamespace, "web-app", 3)
		createDeployment(testNamespace, "pinned", 2)
		annotate("deployment", testNamespace, "pinned", alwaysOnKey+"=true")
	})

	AfterAll(func() {
		deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, testNamespace)
	})

	It("should write the plan and change nothing", func() {
		applyRehearsalSchedule(scheduleName, scheduleNamespace, testNamespace, true)

		By("waiting for the plan in status.rehearsal")
		Eventually(func(g Gomega) {
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.rehearsal.totalWorkloads}")).To(Equal("1"))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName,
				"{range .status.rehearsal.workloads[*]}{.kind} {.name} {.from} {.to}{end}")).To(Equal("Deployment web-app 3 0"))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName,
				"{range .status.rehearsal.skipped[*]}{.name} {.reason}{end}")).To(Equal("pinned always-on"))
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
		Expect(getScheduleField(scheduleNamespace, scheduleName,
			"{.status.conditions[?(@.type=='Ready')].reason}")).To(Equal("Rehearsal"))

		By("verifying web-app keeps running")
		Consistently(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("3"))
		}, 15*time.Second, 5*time.Second).Should(Succeed())
		verifyDeploymentAnnotationMissing(testNamespace, "web-app", "lightsout.techsupport.mk/managed-by")
	})

	It("should apply the schedule when rehearsal goes off", func() {
		applyRehearsalSchedule(scheduleName, scheduleNamespace, testNamespace, false)

		By("waiting for web-app to scale down and the plan to go away")
		Eventually(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("0"))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.rehearsal}")).To(BeEmpty())
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
		Expect(getDeploymentReplicas(testNamespace, "pinned")).To(Equal("2"))
	})
})

// applyRehearsalSchedule applies a LightsOutSchedule that targets one namespace and stays
// in the downscale period all year.
func applyRehearsalSchedule(name, namespace, target string, rehearsal bool) {
	By(fmt.Sprintf("applying LightsOutSchedule %s (rehearsal %t)", name, rehearsal))
	applyAlwaysOnManifest(fmt.Sprintf(`
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutSchedule
metadata:
  name: %s
  namespace: %s
spec:
  upscale: "0 0 31 12 *"
  downscale: "1 0 31 12 *"
  timezone: "UTC"
  rehearsal: %t
  namespaces:
    - %s
`, name, namespace, rehearsal, target), name)
}
