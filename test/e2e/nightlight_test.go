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

const nightLightKey = "lightsout.techsupport.mk/night-light"

var _ = Describe("Night light", Ordered, func() {
	const (
		scheduleNamespace = "lightsout-system"
		testNamespace     = "test-night-light"
		scheduleName      = "test-night-light"
	)

	BeforeAll(func() {
		createNamespaceWithLabels(testNamespace, nil)
		createDeployment(testNamespace, "web-app", 3)
		createDeployment(testNamespace, "batch", 3)
		annotate("deployment", testNamespace, "batch", nightLightKey+"=0")
		createDeployment(testNamespace, "tiny", 1)
	})

	AfterAll(func() {
		deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, testNamespace)
	})

	It("should scale down to the night-light count", func() {
		applyNightLightSchedule(scheduleName, scheduleNamespace, testNamespace, "0 0 31 12 *", "1 0 31 12 *")

		By("waiting for web-app to reach the night light and batch to reach zero")
		Eventually(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("1"))
			g.Expect(getDeploymentReplicas(testNamespace, "batch")).To(Equal("0"))
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
		verifyDeploymentAnnotation(testNamespace, "web-app", "lightsout.techsupport.mk/original-replicas", "3")

		By("verifying tiny, already at the night light, is left alone")
		Consistently(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "tiny")).To(Equal("1"))
		}, 15*time.Second, 5*time.Second).Should(Succeed())
		verifyDeploymentAnnotationMissing(testNamespace, "tiny", "lightsout.techsupport.mk/managed-by")
	})

	It("should restore the original replicas on upscale", func() {
		// Swapped crons: schedule in upscale period all year.
		applyNightLightSchedule(scheduleName, scheduleNamespace, testNamespace, "1 0 31 12 *", "0 0 31 12 *")

		By("waiting for web-app and batch to be restored")
		Eventually(func(g Gomega) {
			g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("3"))
			g.Expect(getDeploymentReplicas(testNamespace, "batch")).To(Equal("3"))
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
		verifyDeploymentAnnotationMissing(testNamespace, "web-app", "lightsout.techsupport.mk/original-replicas")
		Expect(getDeploymentReplicas(testNamespace, "tiny")).To(Equal("1"))
	})
})

// applyNightLightSchedule applies a LightsOutSchedule with nightLight 1 that targets one
// namespace.
func applyNightLightSchedule(name, namespace, target, upscale, downscale string) {
	By(fmt.Sprintf("applying LightsOutSchedule %s (upscale %q, downscale %q)", name, upscale, downscale))
	applyAlwaysOnManifest(fmt.Sprintf(`
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutSchedule
metadata:
  name: %s
  namespace: %s
spec:
  upscale: %q
  downscale: %q
  timezone: "UTC"
  nightLight: 1
  namespaces:
    - %s
`, name, namespace, upscale, downscale, target), name)
}
