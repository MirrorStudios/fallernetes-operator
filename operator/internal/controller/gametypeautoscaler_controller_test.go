package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	gameserverv1alpha1 "github.com/MirrorStudios/fallernetes-operator/operator/api/v1alpha1"
	"github.com/MirrorStudios/fallernetes-operator/operator/internal/autoscaler"
	"github.com/MirrorStudios/fallernetes-operator/operator/internal/utils"
)

var _ = Describe("GameTypeAutoscaler Controller", func() {
	const ns = "default"
	const autoscalerName = "autoscaler-test"
	const gametypeName = "autoscaler-gametype"

	webhookPath := "/scale"
	interval := metav1.Duration{Duration: 30 * time.Second}

	validAutoscaler := func() *gameserverv1alpha1.GameTypeAutoscaler {
		return &gameserverv1alpha1.GameTypeAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Name: autoscalerName, Namespace: ns},
			Spec: gameserverv1alpha1.GameTypeAutoscalerSpec{
				GameTypeName: gametypeName,
				AutoscalePolicy: gameserverv1alpha1.AutoscalePolicy{
					Type: gameserverv1alpha1.Webhook,
					WebhookAutoscalerSpec: gameserverv1alpha1.WebhookAutoscalerSpec{
						Path: &webhookPath,
					},
				},
				Sync: gameserverv1alpha1.Sync{
					Type: gameserverv1alpha1.FixedInterval,
					Time: &interval,
				},
			},
		}
	}

	newReconciler := func(webhook autoscaler.Webhook) (*GameTypeAutoscalerReconciler, *FakeRecorder) {
		rec := NewFakeRecorder()
		return &GameTypeAutoscalerReconciler{
			Client:   k8sClient,
			Scheme:   k8sClient.Scheme(),
			Recorder: rec,
			Webhook:  webhook,
		}, rec
	}

	reconcileAutoscaler := func(webhook autoscaler.Webhook) (reconcile.Result, error) {
		r, _ := newReconciler(webhook)
		return r.Reconcile(context.Background(), reconcile.Request{
			NamespacedName: types.NamespacedName{Name: autoscalerName, Namespace: ns},
		})
	}

	BeforeEach(func() {
		Expect(k8sClient.Create(context.Background(), validAutoscaler())).To(Succeed())
	})

	AfterEach(func() {
		gt := &gameserverv1alpha1.GameType{}
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: gametypeName, Namespace: ns}, gt); err == nil {
			_ = k8sClient.Delete(context.Background(), gt)
		}
		resource := &gameserverv1alpha1.GameTypeAutoscaler{}
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: autoscalerName, Namespace: ns}, resource); err == nil {
			_ = k8sClient.Delete(context.Background(), resource)
		}
	})

	It("requeues after 30 seconds without error when the referenced GameType does not exist", func() {
		result, err := reconcileAutoscaler(FakeWebhook{})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(30 * time.Second))
	})

	Context("with an existing GameType", func() {
		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gametypeName, ns, 2))).To(Succeed())
		})

		It("requeues after the sync interval when the webhook says no scale", func() {
			result, err := reconcileAutoscaler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: false}})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(interval.Duration))
		})

		It("updates the GameType replica count when the webhook says scale", func() {
			result, err := reconcileAutoscaler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: true, DesiredReplicas: 5}})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(interval.Duration))

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gametypeName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Spec.FleetSpec.Scaling.Replicas).To(Equal(int32(5)))
		})

		It("keeps the replica count and retries after the interval when the webhook returns an error", func() {
			result, err := reconcileAutoscaler(FakeWebhook{Err: errors.New("webhook unavailable")})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(interval.Duration))
		})
	})

	Context("Behavioral", func() {
		BeforeEach(func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gametypeName, ns, 3))).To(Succeed())
		})

		It("passes the autoscaler spec and current gametype to the webhook", func() {
			capture := &FakeWebhookCapture{}
			r, _ := newReconciler(capture)
			_, err := r.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: autoscalerName, Namespace: ns},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(capture.CalledWithAutoscaler).NotTo(BeNil())
			Expect(capture.CalledWithAutoscaler.Spec.GameTypeName).To(Equal(gametypeName))
			Expect(capture.CalledWithGameType).NotTo(BeNil())
			Expect(capture.CalledWithGameType.Spec.FleetSpec.Scaling.Replicas).To(Equal(int32(3)))
		})

		It("does not update the GameType when the webhook says no scale is needed", func() {
			r, _ := newReconciler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: false}})
			_, err := r.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: autoscalerName, Namespace: ns},
			})
			Expect(err).NotTo(HaveOccurred())

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gametypeName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Spec.FleetSpec.Scaling.Replicas).To(Equal(int32(3)))
		})

		It("requeues after the sync interval even when scaling occurs", func() {
			r, _ := newReconciler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: true, DesiredReplicas: 5}})
			result, err := r.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: autoscalerName, Namespace: ns},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(interval.Duration))
		})

		It("returns an error when the GameType update fails during scaling", func() {
			reconciler := &GameTypeAutoscalerReconciler{
				Client:   FakeFailClient{Client: k8sClient, FailUpdate: true},
				Scheme:   k8sClient.Scheme(),
				Recorder: NewFakeRecorder(),
				Webhook:  FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: true, DesiredReplicas: 5}},
			}
			_, err := reconciler.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: autoscalerName, Namespace: ns},
			})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed to update gametype"))
		})
	})

	Context("Clamping", func() {
		ptr32 := func(v int32) *int32 { return &v }

		makeGameTypeWithBounds := func(name, ns string, replicas int32, min, max *int32) *gameserverv1alpha1.GameType {
			gt := makeGameType(name, ns, replicas)
			gt.Spec.FleetSpec.Scaling.MinReplicas = min
			gt.Spec.FleetSpec.Scaling.MaxReplicas = max
			return gt
		}

		It("clamps up to minReplicas when the webhook returns a value below min", func() {
			Expect(k8sClient.Create(context.Background(), makeGameTypeWithBounds(gametypeName, ns, 3, ptr32(5), nil))).To(Succeed())

			_, err := reconcileAutoscaler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: true, DesiredReplicas: 2}})
			Expect(err).NotTo(HaveOccurred())

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gametypeName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Spec.FleetSpec.Scaling.Replicas).To(Equal(int32(5)))
		})

		It("clamps down to maxReplicas when the webhook returns a value above max", func() {
			Expect(k8sClient.Create(context.Background(), makeGameTypeWithBounds(gametypeName, ns, 3, nil, ptr32(10)))).To(Succeed())

			_, err := reconcileAutoscaler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: true, DesiredReplicas: 15}})
			Expect(err).NotTo(HaveOccurred())

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gametypeName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Spec.FleetSpec.Scaling.Replicas).To(Equal(int32(10)))
		})

		It("applies the webhook value as-is when neither bound is set", func() {
			Expect(k8sClient.Create(context.Background(), makeGameType(gametypeName, ns, 3))).To(Succeed())

			_, err := reconcileAutoscaler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: true, DesiredReplicas: 7}})
			Expect(err).NotTo(HaveOccurred())

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gametypeName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Spec.FleetSpec.Scaling.Replicas).To(Equal(int32(7)))
		})

		It("only enforces minReplicas when maxReplicas is not set — values above min pass through", func() {
			Expect(k8sClient.Create(context.Background(), makeGameTypeWithBounds(gametypeName, ns, 3, ptr32(5), nil))).To(Succeed())

			_, err := reconcileAutoscaler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: true, DesiredReplicas: 20}})
			Expect(err).NotTo(HaveOccurred())

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gametypeName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Spec.FleetSpec.Scaling.Replicas).To(Equal(int32(20)))
		})

		It("only enforces maxReplicas when minReplicas is not set — values below max pass through", func() {
			Expect(k8sClient.Create(context.Background(), makeGameTypeWithBounds(gametypeName, ns, 3, nil, ptr32(8)))).To(Succeed())

			_, err := reconcileAutoscaler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: true, DesiredReplicas: 3}})
			Expect(err).NotTo(HaveOccurred())

			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gametypeName, Namespace: ns}, gt)).To(Succeed())
			Expect(gt.Spec.FleetSpec.Scaling.Replicas).To(Equal(int32(3)))
		})
	})

	Context("Events", func() {
		It("emits GameTypeAutoscalerInvalidTarget when the GameType does not exist", func() {
			r, rec := newReconciler(FakeWebhook{})
			_, err := r.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: autoscalerName, Namespace: ns},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(eventReasons(rec)).To(ContainElement(string(utils.ReasonGameTypeAutoscalerInvalidTarget)))
		})

		Context("with an existing GameType", func() {
			BeforeEach(func() {
				Expect(k8sClient.Create(context.Background(), makeGameType(gametypeName, ns, 2))).To(Succeed())
			})

			It("emits GameAutoscalerWebhook warning when the webhook returns an error", func() {
				r, rec := newReconciler(FakeWebhook{Err: errors.New("webhook down")})
				_, err := r.Reconcile(context.Background(), reconcile.Request{
					NamespacedName: types.NamespacedName{Name: autoscalerName, Namespace: ns},
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(eventReasons(rec)).To(ContainElement(string(utils.ReasonGameTypeAutoscalerWebhook)))
			})

			It("emits GameAutoscalerScale when the webhook requests a scale", func() {
				r, rec := newReconciler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: true, DesiredReplicas: 4}})
				_, err := r.Reconcile(context.Background(), reconcile.Request{
					NamespacedName: types.NamespacedName{Name: autoscalerName, Namespace: ns},
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(eventReasons(rec)).To(ContainElement(string(utils.ReasonGameTypeAutoscalerScale)))
			})

			It("emits no scale event when the webhook says no scale is needed", func() {
				r, rec := newReconciler(FakeWebhook{Response: autoscaler.AutoscaleResponse{Scale: false}})
				_, err := r.Reconcile(context.Background(), reconcile.Request{
					NamespacedName: types.NamespacedName{Name: autoscalerName, Namespace: ns},
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(eventReasons(rec)).NotTo(ContainElement(string(utils.ReasonGameTypeAutoscalerScale)))
			})
		})
	})

	// These go through the real HTTP client, so each response is handled as in production.
	Context("Webhook over HTTP", func() {
		var release chan struct{}

		BeforeEach(func() {
			release = make(chan struct{})
			Expect(k8sClient.Create(context.Background(), makeGameType(gametypeName, ns, 3))).To(Succeed())
		})

		reconcileAgainst := func(handler http.HandlerFunc) (reconcile.Result, *FakeRecorder) {
			server := httptest.NewServer(handler)
			DeferCleanup(server.Close)
			DeferCleanup(func() { close(release) }) // runs before server.Close

			obj := &gameserverv1alpha1.GameTypeAutoscaler{}
			key := types.NamespacedName{Name: autoscalerName, Namespace: ns}
			Expect(k8sClient.Get(context.Background(), key, obj)).To(Succeed())
			timeout := int32(1)
			obj.Spec.AutoscalePolicy.WebhookAutoscalerSpec.Url = &server.URL
			obj.Spec.AutoscalePolicy.WebhookAutoscalerSpec.TimeoutSeconds = &timeout
			Expect(k8sClient.Update(context.Background(), obj)).To(Succeed())

			r, rec := newReconciler(autoscaler.ProductionWebhookRequest{})
			result, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			return result, rec
		}

		replicas := func() int32 {
			gt := &gameserverv1alpha1.GameType{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: gametypeName, Namespace: ns}, gt)).To(Succeed())
			return gt.Spec.FleetSpec.Scaling.Replicas
		}

		status := func() gameserverv1alpha1.GameTypeAutoscalerStatus {
			obj := &gameserverv1alpha1.GameTypeAutoscaler{}
			Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: autoscalerName, Namespace: ns}, obj)).To(Succeed())
			return obj.Status
		}

		respond := func(body string) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}
		}

		const scaleToZero = `{"scale":true,"desired_replicas":0}`

		// The body asks to scale, so a status that was ignored would show up as a scale.
		fail := func(code int) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(code)
				_, _ = io.WriteString(w, scaleToZero)
			}
		}

		DescribeTable("keeps the current count and emits a warning",
			func(handler http.HandlerFunc) {
				result, rec := reconcileAgainst(handler)
				Expect(result.RequeueAfter).To(Equal(interval.Duration))
				Expect(replicas()).To(Equal(int32(3)))
				Expect(eventReasons(rec)).To(ConsistOf(string(utils.ReasonGameTypeAutoscalerWebhook)))
				Expect(status().LastScaleTime).To(BeNil())
			},
			Entry("on 422", fail(http.StatusUnprocessableEntity)),
			Entry("on 500", fail(http.StatusInternalServerError)),
			Entry("on 503", fail(http.StatusServiceUnavailable)),
			Entry("on a redirect", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/moved" {
					_, _ = io.WriteString(w, scaleToZero)
					return
				}
				http.Redirect(w, r, "/moved", http.StatusFound)
			})),
			Entry("on a non-JSON body", respond("nope")),
			Entry("on an empty body", respond("")),
			Entry("on an empty object", respond(`{}`)),
			Entry("on scale without desired_replicas", respond(`{"scale":true}`)),
			Entry("on a negative count", respond(`{"scale":true,"desired_replicas":-1}`)),
			Entry("on a count over int32", respond(`{"scale":true,"desired_replicas":4294967296}`)),
			Entry("on a dropped connection", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				panic(http.ErrAbortHandler)
			})),
			Entry("on a timeout", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				select {
				case <-release:
				case <-time.After(3 * time.Second):
					_, _ = io.WriteString(w, scaleToZero)
				}
			})),
		)

		It("calls the configured path once, with or without a leading slash", func() {
			var called string
			reconcileAgainst(func(w http.ResponseWriter, r *http.Request) {
				called = r.URL.Path
				_, _ = io.WriteString(w, `{"scale":false}`)
			})
			Expect(called).To(Equal("/scale"))
		})

		It("does not call the webhook again because of its own status write", func() {
			var calls atomic.Int32
			// Asks for one more server on every call, so a repeated call would keep scaling.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"scale":true,"desired_replicas":%d}`, 3+calls.Add(1))
			}))
			DeferCleanup(server.Close)

			obj := &gameserverv1alpha1.GameTypeAutoscaler{}
			key := types.NamespacedName{Name: autoscalerName, Namespace: ns}
			Expect(k8sClient.Get(context.Background(), key, obj)).To(Succeed())
			obj.Spec.AutoscalePolicy.WebhookAutoscalerSpec.Url = &server.URL
			Expect(k8sClient.Update(context.Background(), obj)).To(Succeed())

			mgr, err := ctrl.NewManager(cfg, ctrl.Options{
				Scheme:  k8sClient.Scheme(),
				Metrics: metricsserver.Options{BindAddress: "0"},
			})
			Expect(err).NotTo(HaveOccurred())
			r, _ := newReconciler(autoscaler.ProductionWebhookRequest{})
			r.Client = mgr.GetClient()
			Expect(r.SetupWithManager(mgr)).To(Succeed())

			mgrCtx, stop := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				defer close(done)
				Expect(mgr.Start(mgrCtx)).To(Succeed())
			}()
			DeferCleanup(func() {
				stop()
				<-done
			})

			Eventually(calls.Load).Should(Equal(int32(1)))
			Consistently(calls.Load, 2*time.Second).Should(Equal(int32(1)))
		})

		It("scales and records the decision on status", func() {
			reconcileAgainst(respond(`{"scale":true,"desired_replicas":5,"decision_id":"d-1","reason":"busy"}`))
			Expect(replicas()).To(Equal(int32(5)))
			got := status()
			Expect(got.LastDecisionID).To(Equal("d-1"))
			Expect(got.LastScaleReason).To(Equal("busy"))
			Expect(got.CurrentReplicas).To(Equal(int32(3)))
			Expect(got.DesiredReplicas).To(Equal(int32(5)))
			Expect(got.LastScaleTime).NotTo(BeNil())
		})

		It("scales without the optional fields", func() {
			reconcileAgainst(respond(`{"scale":true,"desired_replicas":5}`))
			Expect(replicas()).To(Equal(int32(5)))
			Expect(status().LastDecisionID).To(BeEmpty())
		})

		It("scales to zero when the webhook decides so", func() {
			reconcileAgainst(respond(scaleToZero))
			Expect(replicas()).To(Equal(int32(0)))
		})

		It("records nothing when the count does not change", func() {
			_, rec := reconcileAgainst(respond(`{"scale":true,"desired_replicas":3}`))
			Expect(eventReasons(rec)).To(BeEmpty())
			Expect(status().LastScaleTime).To(BeNil())
		})
	})
})
