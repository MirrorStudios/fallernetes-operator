//go:build e2e
// +build e2e

package e2e

import (
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/MirrorStudios/fallernetes-operator/operator/test/utils"
)

func fleetTests() {
	It("should create Running pods for a Fleet", func() {
		const name = "e2e-fleet-test"
		DeferCleanup(func() {
			cmd := exec.Command("kubectl", "delete", "fleet", name, "-n", testNamespace,
				"--wait=false", "--ignore-not-found=true")
			_, _ = utils.Run(cmd)
		})

		By("applying a Fleet manifest")
		tmpFile := writeFleetManifest(name, testNamespace, 2)
		cmd := exec.Command("kubectl", "apply", "-f", tmpFile)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())

		By("waiting for 2 pods to appear with the fleet label")
		Eventually(waitForFleetPods(name, testNamespace, 2), 2*time.Minute, 5*time.Second).Should(Succeed())

		By("verifying all pods reach Running phase")
		Eventually(waitForFleetPodsRunning(name, testNamespace), 3*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("should remove all Servers and Pods when a Fleet is deleted", func() {
		const name = "e2e-fleet-del-test"
		DeferCleanup(func() {
			cmd := exec.Command("kubectl", "delete", "fleet", name, "-n", testNamespace,
				"--wait=false", "--ignore-not-found=true")
			_, _ = utils.Run(cmd)
		})

		By("creating a Fleet with 2 replicas")
		tmpFile := writeFleetManifest(name, testNamespace, 2)
		cmd := exec.Command("kubectl", "apply", "-f", tmpFile)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())

		By("waiting for 2 pods to be Running")
		Eventually(waitForFleetPods(name, testNamespace, 2), 2*time.Minute, 5*time.Second).Should(Succeed())
		Eventually(waitForFleetPodsRunning(name, testNamespace), 3*time.Minute, 5*time.Second).Should(Succeed())

		By("deleting the Fleet")
		cmd = exec.Command("kubectl", "delete", "fleet", name, "-n", testNamespace, "--wait=false")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())

		By("waiting for all Pods with the fleet label to disappear")
		Eventually(waitForFleetPods(name, testNamespace, 0), 3*time.Minute, 5*time.Second).Should(Succeed())

		By("waiting for all Server CRs with the fleet label to disappear")
		Eventually(waitForFleetServers(name, testNamespace, 0), 3*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("should remove excess pods when a Fleet is scaled down", func() {
		const name = "e2e-fleet-scaledown-test"
		DeferCleanup(func() {
			cmd := exec.Command("kubectl", "delete", "fleet", name, "-n", testNamespace,
				"--wait=false", "--ignore-not-found=true")
			_, _ = utils.Run(cmd)
		})

		By("applying a Fleet with 3 replicas")
		tmpFile := writeFleetManifest(name, testNamespace, 3)
		cmd := exec.Command("kubectl", "apply", "-f", tmpFile)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())

		By("waiting for 3 pods to appear")
		Eventually(waitForFleetPods(name, testNamespace, 3), 2*time.Minute, 5*time.Second).Should(Succeed())

		By("checking the Fleet's disruption budget is in place, so scale-down must not rely on eviction")
		Eventually(func(g Gomega) {
			output, err := utils.Run(exec.Command("kubectl", "get", "pdb", name, "-n", testNamespace,
				"-o", "jsonpath={.status.expectedPods}/{.status.disruptionsAllowed}"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(output).To(Equal("3/0"), "the budget must count every pod and allow no evictions")
		}, time.Minute, 5*time.Second).Should(Succeed())

		By("patching fleet replicas down to 1")
		cmd = exec.Command("kubectl", "patch", "fleet", name,
			"-n", testNamespace,
			"--type=merge",
			"-p", `{"spec":{"scaling":{"replicas":1}}}`,
		)
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())

		By("waiting until only 1 pod remains")
		Eventually(waitForFleetPods(name, testNamespace, 1), 2*time.Minute, 5*time.Second).Should(Succeed())

		By("waiting until only 1 Server CR remains")
		Eventually(waitForFleetServers(name, testNamespace, 1), 2*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("should refuse to drain a game-server pod and keep the server running", func() {
		const name = "e2e-fleet-drain-test"
		DeferCleanup(func() {
			cmd := exec.Command("kubectl", "delete", "fleet", name, "-n", testNamespace,
				"--wait=false", "--ignore-not-found=true")
			_, _ = utils.Run(cmd)
		})

		By("creating a Fleet with 1 replica")
		tmpFile := writeFleetManifest(name, testNamespace, 1)
		cmd := exec.Command("kubectl", "apply", "-f", tmpFile)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())

		Eventually(waitForFleetPods(name, testNamespace, 1), 2*time.Minute, 5*time.Second).Should(Succeed())
		Eventually(waitForFleetPodsRunning(name, testNamespace), 3*time.Minute, 5*time.Second).Should(Succeed())

		By("waiting for the Fleet's disruption budget to allow no disruptions")
		Eventually(func(g Gomega) {
			cmd := exec.Command("kubectl", "get", "pdb", name, "-n", testNamespace,
				"-o", "jsonpath={.status.observedGeneration}/{.status.expectedPods}/{.status.disruptionsAllowed}")
			output, err := utils.Run(cmd)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(output).To(Equal("1/1/0"))
		}, 2*time.Minute, 5*time.Second).Should(Succeed())

		cmd = exec.Command("kubectl", "get", "pods", "-l", "fleet="+name, "-n", testNamespace,
			"-o", "jsonpath={.items[0].metadata.name} {.items[0].spec.nodeName}")
		output, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())
		fields := strings.Fields(output)
		Expect(fields).To(HaveLen(2))
		podName, nodeName := fields[0], fields[1]

		By("draining the node, limited to the game-server pod")
		DeferCleanup(func() {
			_, _ = utils.Run(exec.Command("kubectl", "uncordon", nodeName))
		})
		cmd = exec.Command("kubectl", "drain", nodeName,
			"--pod-selector=fleet="+name,
			"--ignore-daemonsets",
			"--delete-emptydir-data",
			"--timeout=30s",
		)
		output, err = utils.Run(cmd)
		Expect(err).To(HaveOccurred(), "drain must not succeed while the budget refuses evictions")
		Expect(output).To(ContainSubstring("disruption budget"))

		By("verifying the game-server pod is still running and not terminating")
		cmd = exec.Command("kubectl", "get", "pod", podName, "-n", testNamespace,
			"-o", "jsonpath={.status.phase}/{.metadata.deletionTimestamp}")
		output, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(Equal("Running/"))
		Eventually(waitForFleetServers(name, testNamespace, 1), 10*time.Second, 2*time.Second).Should(Succeed())
	})

	It("should garbage-collect the disruption budget when its Fleet is deleted", func() {
		const name = "e2e-fleet-pdb-gc-test"
		DeferCleanup(func() {
			cmd := exec.Command("kubectl", "delete", "fleet", name, "-n", testNamespace,
				"--wait=false", "--ignore-not-found=true")
			_, _ = utils.Run(cmd)
		})

		tmpFile := writeFleetManifest(name, testNamespace, 1)
		cmd := exec.Command("kubectl", "apply", "-f", tmpFile)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred())

		By("waiting for the disruption budget to exist")
		Eventually(func(g Gomega) {
			_, err := utils.Run(exec.Command("kubectl", "get", "pdb", name, "-n", testNamespace))
			g.Expect(err).NotTo(HaveOccurred())
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
		Eventually(waitForFleetPodsRunning(name, testNamespace), 3*time.Minute, 5*time.Second).Should(Succeed())

		By("deleting the Fleet")
		_, err = utils.Run(exec.Command("kubectl", "delete", "fleet", name, "-n", testNamespace, "--wait=false"))
		Expect(err).NotTo(HaveOccurred())

		By("waiting for the disruption budget to be removed")
		Eventually(func(g Gomega) {
			output, err := utils.Run(exec.Command("kubectl", "get", "pdb", "-n", testNamespace,
				"--field-selector=metadata.name="+name, "-o", "jsonpath={.items[*].metadata.name}"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(strings.TrimSpace(output)).To(BeEmpty())
		}, 3*time.Minute, 5*time.Second).Should(Succeed())
	})
}
