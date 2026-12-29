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

var _ = Describe("Shifts", Ordered, func() {
	const (
		scheduleNamespace = "lightsout-system"
		testNamespace     = "test-shifts"
		scheduleName      = "test-shifts"

		// Down all year.
		closedShift = `
    - name: closed
      upscale: "0 0 31 12 *"
      downscale: "1 0 31 12 *"`
		// Up all year.
		openShift = `
    - name: open
      upscale: "1 0 31 12 *"
      downscale: "0 0 31 12 *"`
	)

	BeforeAll(func() {
		createNamespaceWithLabels(testNamespace, nil)
		createDeployment(testNamespace, "web-app", 3)
	})

	AfterAll(func() {
		deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, testNamespace)
	})

	It("should scale down when no shift is up", func() {
		applyShiftSchedule(scheduleName, scheduleNamespace, testNamespace, closedShift)

		By("waiting for web-app to scale down")
		Eventually(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("0"))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.state}")).To(Equal("Down"))
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("should scale up when one shift is up", func() {
		applyShiftSchedule(scheduleName, scheduleNamespace, testNamespace, closedShift+openShift)

		By("waiting for web-app to scale up")
		Eventually(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("3"))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.state}")).To(Equal("Up"))
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
	})
})

// applyShiftSchedule applies a LightsOutSchedule with the given spec.shifts entries
// and no top-level upscale and downscale.
func applyShiftSchedule(name, namespace, target, shifts string) {
	By(fmt.Sprintf("applying LightsOutSchedule %s with shifts", name))
	applyAlwaysOnManifest(fmt.Sprintf(`
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutSchedule
metadata:
  name: %s
  namespace: %s
spec:
  timezone: "UTC"
  namespaces:
    - %s
  shifts:%s
`, name, namespace, target, shifts), name)
}
