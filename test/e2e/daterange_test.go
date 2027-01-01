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

	"github.com/gjorgji-ts/lightsout/internal/constants"
)

var _ = Describe("Date ranges", Ordered, func() {
	const (
		scheduleNamespace = "lightsout-system"
		testNamespace     = "test-date-ranges"
		scheduleName      = "test-date-ranges"
	)

	// Range times are UTC wall time, the schedule's timezone.
	now := time.Now().UTC().Truncate(time.Second)
	offRange := fmt.Sprintf(`
  lightsOff:
    - name: holiday
      from: %q
      to: %q`, now.Add(-time.Hour).Format(constants.DateRangeLayout), now.Add(24*time.Hour).Format(constants.DateRangeLayout))
	onEnd := now.Add(2 * time.Hour)
	onRange := fmt.Sprintf(`
  lightsOn:
    - name: hotfix
      from: %q
      to: %q`, now.Add(-time.Hour).Format(constants.DateRangeLayout), onEnd.Format(constants.DateRangeLayout))

	BeforeAll(func() {
		createNamespaceWithLabels(testNamespace, nil)
		createDeployment(testNamespace, "web-app", 3)
	})

	AfterAll(func() {
		deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, testNamespace)
	})

	It("should scale down inside a lightsOff range while the cron is up", func() {
		applyDateRangeSchedule(scheduleName, scheduleNamespace, testNamespace, offRange)

		By("waiting for web-app to scale down")
		Eventually(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("0"))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.state}")).To(Equal("Down"))
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("should scale up inside a lightsOn range that overlaps the lightsOff range", func() {
		applyDateRangeSchedule(scheduleName, scheduleNamespace, testNamespace, offRange+onRange)

		By("waiting for web-app to scale up and the next downscale at the lightsOn end")
		Eventually(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("3"))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.state}")).To(Equal("Up"))
			g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.nextDownscaleTime}")).
				To(Equal(onEnd.Format(time.RFC3339)))
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
	})
})

// applyDateRangeSchedule applies a LightsOutSchedule whose cron stays in the upscale
// period all year, with the given date range YAML under spec.
func applyDateRangeSchedule(name, namespace, target, dateRanges string) {
	By(fmt.Sprintf("applying LightsOutSchedule %s with date ranges", name))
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
    - %s%s
`, name, namespace, target, dateRanges), name)
}
