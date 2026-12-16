//go:build e2e

package e2e

import (
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/MirrorStudios/fallernetes-operator/operator/test/utils"
)

// gatedShutdownCmd follows the sidecar shutdown protocol but only allows deletion once
// /tmp/allow exists, so the test decides when the game server lets go.
const gatedShutdownCmd = `while true; do ` +
	`if [ -f /tmp/allow ] && wget -qO- http://localhost:8080/shutdown 2>/dev/null | grep -q 'true'; then ` +
	`wget -qO- --post-data='{"allowed":true}' http://localhost:8080/allow_delete 2>/dev/null; exit 0; fi; ` +
	`sleep 2; done`

const drainingTaint = "fleet.falloria.dev/draining"

func drainTests() {
	It("should move a Fleet's game server off a draining node, stopping it only once its sidecar allows", func() {
		const name = "e2e-drain-test"
		DeferCleanup(func() {
			allowFleetDeletion(name)
			_, _ = utils.Run(exec.Command("kubectl", "delete", "fleet", name, "-n", testNamespace,
				"--wait=false", "--ignore-not-found=true"))
		})

		By("creating a Fleet with 1 replica")
		tmpFile := writeFleetManifestWithCommand(name, testNamespace, 1, gatedShutdownCmd)
		_, err := utils.Run(exec.Command("kubectl", "apply", "-f", tmpFile))
		Expect(err).NotTo(HaveOccurred())
		Eventually(waitForFleetPods(name, testNamespace, 1), 2*time.Minute, 5*time.Second).Should(Succeed())
		Eventually(waitForFleetPodsRunning(name, testNamespace), 3*time.Minute, 5*time.Second).Should(Succeed())

		output, err := utils.Run(exec.Command("kubectl", "get", "pods", "-l", "fleet="+name, "-n", testNamespace,
			"-o", "jsonpath={.items[0].metadata.name} {.items[0].spec.nodeName}"))
		Expect(err).NotTo(HaveOccurred())
		fields := strings.Fields(output)
		Expect(fields).To(HaveLen(2))
		oldPod, nodeName := fields[0], fields[1]
		oldServer := strings.TrimSuffix(oldPod, "-pod")

		By("cordoning and tainting the node the way fleetd does")
		DeferCleanup(func() {
			_, _ = utils.Run(exec.Command("kubectl", "taint", "node", nodeName, drainingTaint+"-"))
			_, _ = utils.Run(exec.Command("kubectl", "uncordon", nodeName))
		})
		_, err = utils.Run(exec.Command("kubectl", "cordon", nodeName))
		Expect(err).NotTo(HaveOccurred())
		_, err = utils.Run(exec.Command("kubectl", "taint", "node", nodeName, drainingTaint+"=e2e:NoSchedule"))
		Expect(err).NotTo(HaveOccurred())

		By("waiting for a replacement to run on another node")
		Eventually(func(g Gomega) {
			output, err := utils.Run(exec.Command("kubectl", "get", "pods", "-l", "fleet="+name, "-n", testNamespace,
				"-o", `jsonpath={range .items[*]}{.metadata.name} {.spec.nodeName} {.status.phase}{"\n"}{end}`))
			g.Expect(err).NotTo(HaveOccurred())
			found := false
			for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
				f := strings.Fields(line)
				if len(f) == 3 && f[0] != oldPod && f[1] != nodeName && f[2] == "Running" {
					found = true
				}
			}
			g.Expect(found).To(BeTrue(), "no running replacement off %s yet:\n%s", nodeName, output)
		}, 3*time.Minute, 5*time.Second).Should(Succeed())

		By("waiting for the old server to start its shutdown handshake")
		Eventually(func(g Gomega) {
			output, err := utils.Run(exec.Command("kubectl", "get", "server", oldServer, "-n", testNamespace,
				"-o", "jsonpath={.metadata.deletionTimestamp}"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(output).NotTo(BeEmpty())
		}, 2*time.Minute, 5*time.Second).Should(Succeed())

		By("checking drain progress is reported on the node")
		Eventually(func(g Gomega) {
			output, err := utils.Run(exec.Command("kubectl", "get", "events", "-A",
				"--field-selector", "involvedObject.kind=Node,involvedObject.name="+nodeName+",reason=GameServerDrainProgress",
				"-o", "name"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(strings.TrimSpace(output)).NotTo(BeEmpty())
		}, time.Minute, 5*time.Second).Should(Succeed())

		By("checking the old server keeps running until its game server allows deletion")
		Consistently(func(g Gomega) {
			output, err := utils.Run(exec.Command("kubectl", "get", "pod", oldPod, "-n", testNamespace,
				"-o", "jsonpath={.status.phase}"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(output).To(Equal("Running"))
		}, 20*time.Second, 5*time.Second).Should(Succeed())

		By("letting the game server allow deletion")
		_, err = utils.Run(exec.Command("kubectl", "exec", oldPod, "-n", testNamespace, "-c", "game-server",
			"--", "touch", "/tmp/allow"))
		Expect(err).NotTo(HaveOccurred())

		By("waiting for the old server to be removed")
		Eventually(func(g Gomega) {
			output, err := utils.Run(exec.Command("kubectl", "get", "server", oldServer, "-n", testNamespace,
				"--ignore-not-found", "-o", "name"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(strings.TrimSpace(output)).To(BeEmpty())
		}, 2*time.Minute, 5*time.Second).Should(Succeed())

		By("checking the Fleet is back to one server, off the draining node")
		Eventually(waitForFleetServers(name, testNamespace, 1), time.Minute, 5*time.Second).Should(Succeed())
		Eventually(waitForFleetPods(name, testNamespace, 1), 2*time.Minute, 5*time.Second).Should(Succeed())
		output, err = utils.Run(exec.Command("kubectl", "get", "pods", "-l", "fleet="+name, "-n", testNamespace,
			"-o", "jsonpath={.items[*].spec.nodeName}"))
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Fields(output)).NotTo(ContainElement(nodeName))

		// The suite deletes all fleets before this spec's cleanup runs, so the gated
		// replacement must be allowed to stop now.
		allowFleetDeletion(name)
	})
}

// allowFleetDeletion lets every game server of the fleet that runs gatedShutdownCmd stop.
func allowFleetDeletion(fleetName string) {
	output, _ := utils.Run(exec.Command("kubectl", "get", "pods", "-l", "fleet="+fleetName, "-n", testNamespace,
		"-o", "jsonpath={.items[*].metadata.name}"))
	for pod := range strings.FieldsSeq(output) {
		_, _ = utils.Run(exec.Command("kubectl", "exec", pod, "-n", testNamespace, "-c", "game-server",
			"--", "touch", "/tmp/allow"))
	}
}
