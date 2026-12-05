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
	"os"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/gjorgji-ts/lightsout/test/utils"
)

const alwaysOnKey = "lightsout.techsupport.mk/always-on"

var _ = Describe("Always-on annotation", Ordered, func() {
	const scheduleNamespace = "lightsout-system"

	Context("Always-on workload", func() {
		const (
			testNamespace = "test-always-on-workload"
			scheduleName  = "test-always-on-workload"
		)

		BeforeAll(func() {
			createNamespaceWithLabels(testNamespace, nil)
			createDeployment(testNamespace, "web-app", 2)
			createDeployment(testNamespace, "webhook", 2)
			annotate("deployment", testNamespace, "webhook", alwaysOnKey+"=true")
		})

		AfterAll(func() {
			deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, testNamespace)
		})

		It("should leave an always-on workload running and report it in status", func() {
			applyClusterSchedule(scheduleName, scheduleNamespace, "UTC", testNamespace)

			By("waiting for web-app to be scaled down")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(testNamespace, "web-app")).To(Equal("0"))
			}, 2*time.Minute, 5*time.Second).Should(Succeed())

			By("verifying webhook keeps its replicas and is not claimed")
			Consistently(func(g Gomega) {
				g.Expect(getDeploymentReplicas(testNamespace, "webhook")).To(Equal("2"))
			}, 15*time.Second, 5*time.Second).Should(Succeed())
			verifyDeploymentAnnotationMissing(testNamespace, "webhook", "lightsout.techsupport.mk/managed-by")

			By("verifying status.skippedWorkloads lists webhook")
			Eventually(func(g Gomega) {
				g.Expect(getScheduleField(scheduleNamespace, scheduleName, skippedJSONPath)).
					To(Equal(fmt.Sprintf("Deployment %s webhook always-on", testNamespace)))
			}, 30*time.Second, 5*time.Second).Should(Succeed())
		})
	})

	Context("Always-on namespace in a cluster schedule", func() {
		const (
			scheduledNamespace = "test-always-on-ns-dev"
			alwaysOnNamespace  = "test-always-on-ns-shared"
			scheduleName       = "test-always-on-namespace"
		)

		BeforeAll(func() {
			createNamespaceWithLabels(scheduledNamespace, nil)
			createNamespaceWithLabels(alwaysOnNamespace, nil)
			annotate("ns", "", alwaysOnNamespace, alwaysOnKey+"=true")
			createDeployment(scheduledNamespace, "dev-app", 2)
			createDeployment(alwaysOnNamespace, "shared-app", 2)
		})

		AfterAll(func() {
			deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, scheduledNamespace, alwaysOnNamespace)
		})

		It("should skip the always-on namespace whole", func() {
			applyClusterSchedule(scheduleName, scheduleNamespace, "UTC", scheduledNamespace, alwaysOnNamespace)

			By("waiting for dev-app to be scaled down")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(scheduledNamespace, "dev-app")).To(Equal("0"))
			}, 2*time.Minute, 5*time.Second).Should(Succeed())

			By("verifying shared-app keeps its replicas")
			Consistently(func(g Gomega) {
				g.Expect(getDeploymentReplicas(alwaysOnNamespace, "shared-app")).To(Equal("2"))
			}, 15*time.Second, 5*time.Second).Should(Succeed())

			By("verifying status leaves the namespace out and reports it as skipped")
			Eventually(func(g Gomega) {
				g.Expect(getScheduleField(scheduleNamespace, scheduleName, "{.status.namespaces[*]}")).
					To(Equal(scheduledNamespace))
				g.Expect(getScheduleField(scheduleNamespace, scheduleName, skippedJSONPath)).
					To(Equal(fmt.Sprintf("Namespace  %s always-on", alwaysOnNamespace)))
			}, 30*time.Second, 5*time.Second).Should(Succeed())
		})
	})

	Context("Annotation added after downscale", func() {
		const (
			testNamespace = "test-always-on-late"
			scheduleName  = "test-always-on-late"
		)

		BeforeAll(func() {
			createNamespaceWithLabels(testNamespace, nil)
			createDeployment(testNamespace, "late-app", 3)
		})

		AfterAll(func() {
			deleteAll("lightsoutschedule", scheduleName, scheduleNamespace, testNamespace)
		})

		It("should restore a workload that gets the annotation while down", func() {
			applyClusterSchedule(scheduleName, scheduleNamespace, "UTC", testNamespace)

			By("waiting for late-app to be scaled down")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(testNamespace, "late-app")).To(Equal("0"))
			}, 2*time.Minute, 5*time.Second).Should(Succeed())

			By("adding the always-on annotation")
			annotate("deployment", testNamespace, "late-app", alwaysOnKey+"=true")

			// Nothing watches workloads, so a spec change starts the next reconcile.
			// Etc/UTC keeps the same period as UTC.
			By("changing the schedule spec to start a reconcile")
			applyClusterSchedule(scheduleName, scheduleNamespace, "Etc/UTC", testNamespace)

			By("waiting for late-app to be restored")
			Eventually(func(g Gomega) {
				g.Expect(getDeploymentReplicas(testNamespace, "late-app")).To(Equal("3"))
			}, 2*time.Minute, 5*time.Second).Should(Succeed())
			verifyDeploymentAnnotationMissing(testNamespace, "late-app", "lightsout.techsupport.mk/managed-by")
			verifyDeploymentAnnotationMissing(testNamespace, "late-app", "lightsout.techsupport.mk/original-replicas")
		})
	})

	Context("Always-on namespace with a namespace schedule", func() {
		const (
			testNamespace = "test-always-on-ns-schedule"
			scheduleName  = "test-always-on-ns-schedule"
		)

		BeforeAll(func() {
			createNamespaceWithLabels(testNamespace, nil)
			annotate("ns", "", testNamespace, alwaysOnKey+"=true")
			createDeployment(testNamespace, "team-app", 2)
		})

		AfterAll(func() {
			deleteAll("lightsoutnamespaceschedule", scheduleName, testNamespace, testNamespace)
		})

		It("should scale nothing and report the namespace as skipped", func() {
			applyAlwaysOnManifest(fmt.Sprintf(`
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutNamespaceSchedule
metadata:
  name: %s
  namespace: %s
spec:
  upscale: "0 0 31 12 *"
  downscale: "0 0 1 1 *"
  timezone: "UTC"
`, scheduleName, testNamespace), scheduleName)

			By("waiting for the schedule to report Down with the namespace skipped")
			Eventually(func(g Gomega) {
				g.Expect(getNamespaceScheduleField(testNamespace, scheduleName, "{.status.state}")).To(Equal("Down"))
				g.Expect(getNamespaceScheduleField(testNamespace, scheduleName, skippedJSONPath)).
					To(Equal(fmt.Sprintf("Namespace  %s always-on", testNamespace)))
			}, 2*time.Minute, 5*time.Second).Should(Succeed())

			By("verifying team-app keeps its replicas")
			Consistently(func(g Gomega) {
				g.Expect(getDeploymentReplicas(testNamespace, "team-app")).To(Equal("2"))
			}, 15*time.Second, 5*time.Second).Should(Succeed())
			verifyDeploymentAnnotationMissing(testNamespace, "team-app", "lightsout.techsupport.mk/managed-by")
		})
	})
})

// skippedJSONPath prints each status.skippedWorkloads entry as
// "kind namespace name reason". A Namespace entry has an empty namespace field.
const skippedJSONPath = `{range .status.skippedWorkloads[*]}{.kind} {.namespace} {.name} {.reason}{end}`

// applyClusterSchedule applies a LightsOutSchedule that is in its downscale period
// for the whole year, targeting the given namespaces.
func applyClusterSchedule(name, namespace, timezone string, targets ...string) {
	By(fmt.Sprintf("applying LightsOutSchedule %s (timezone %s)", name, timezone))
	applyAlwaysOnManifest(fmt.Sprintf(`
apiVersion: lightsout.techsupport.mk/v1alpha1
kind: LightsOutSchedule
metadata:
  name: %s
  namespace: %s
spec:
  upscale: "0 0 31 12 *"
  downscale: "0 0 1 1 *"
  timezone: %q
  namespaces:
    - %s
`, name, namespace, timezone, strings.Join(targets, "\n    - ")), name)
}

// annotate sets an annotation with kubectl. An empty namespace means a
// cluster-scoped object.
func annotate(kind, namespace, name, keyValue string) {
	args := []string{"annotate", kind, name, keyValue, "--overwrite"}
	if namespace != "" {
		args = append(args, "-n", namespace)
	}
	_, err := utils.Run(exec.Command("kubectl", args...))
	Expect(err).NotTo(HaveOccurred())
}

// deleteAll deletes the schedule first, so its finalizer restores workloads while
// the namespaces still exist, then deletes the namespaces. It does not wait for a
// namespace to go: one pod with a finalizer would otherwise freeze every later spec.
func deleteAll(scheduleKind, scheduleName, scheduleNamespace string, namespaces ...string) {
	_, _ = utils.Run(exec.Command("kubectl", "delete", scheduleKind, scheduleName, "-n", scheduleNamespace, "--ignore-not-found"))
	for _, ns := range namespaces {
		_, _ = utils.Run(exec.Command("kubectl", "delete", "ns", ns, "--ignore-not-found", "--wait=false"))
	}
}

// applyAlwaysOnManifest writes a manifest to a temp file and applies it.
func applyAlwaysOnManifest(manifest, name string) {
	path := fmt.Sprintf("/tmp/lightsout-e2e-always-on-%s.yaml", name)
	Expect(os.WriteFile(path, []byte(manifest), 0o644)).To(Succeed())
	_, err := utils.Run(exec.Command("kubectl", "apply", "-f", path))
	Expect(err).NotTo(HaveOccurred())
}
