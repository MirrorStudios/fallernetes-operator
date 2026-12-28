package autoscaler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/MirrorStudios/fallernetes-operator/operator/api/v1alpha1"
)

type Webhook interface {
	SendScaleWebhookRequest(autoscaler *v1alpha1.GameTypeAutoscaler, gametype *v1alpha1.GameType) (AutoscaleResponse, error)
}

const (
	defaultTimeout   = 10 * time.Second
	maxResponseBytes = 1 << 20
	// The body ends up in an event message, which must stay short
	maxExcerptBytes = 256
)

func excerpt(body []byte) string {
	return string(body[:min(len(body), maxExcerptBytes)])
}

type ProductionWebhookRequest struct{}

func (w ProductionWebhookRequest) SendScaleWebhookRequest(autoscaler *v1alpha1.GameTypeAutoscaler,
	gametype *v1alpha1.GameType) (AutoscaleResponse, error) {
	autoscalerSpec := autoscaler.Spec.AutoscalePolicy.WebhookAutoscalerSpec

	var url string
	if autoscalerSpec.Url != nil {
		url = *autoscalerSpec.Url
	} else {
		service := autoscalerSpec.Service
		if service == nil {
			return AutoscaleResponse{}, errors.New("missing url and service")
		}
		url = fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", service.Name, service.Namespace, service.Port)
	}
	if autoscalerSpec.Path == nil {
		return AutoscaleResponse{}, errors.New("missing path")
	}
	path := *autoscalerSpec.Path
	url = strings.TrimSuffix(url, "/") + "/" + strings.TrimPrefix(path, "/")

	timeout := defaultTimeout
	if autoscalerSpec.TimeoutSeconds != nil {
		timeout = time.Duration(*autoscalerSpec.TimeoutSeconds) * time.Second
	}
	httpClient := &http.Client{
		Timeout: timeout,
		// A followed redirect can turn the POST into a GET, so treat it as a failed call.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	request := AutoscaleRequest{
		GameName:        autoscaler.Spec.GameTypeName,
		CurrentReplicas: int(gametype.Spec.FleetSpec.Scaling.Replicas),
	}
	requestBody, err := json.Marshal(request)
	if err != nil {
		return AutoscaleResponse{}, err
	}

	req, err := http.NewRequest("POST", url, bytes.NewBuffer(requestBody))
	if err != nil {
		return AutoscaleResponse{}, err
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return AutoscaleResponse{}, err
	}

	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return AutoscaleResponse{}, err
	}

	if resp.StatusCode != http.StatusOK {
		return AutoscaleResponse{}, fmt.Errorf("invalid request response: %d. Raw response: %s", resp.StatusCode, excerpt(bodyBytes))
	}

	response, err := decodeResponse(bodyBytes)
	if err != nil {
		return AutoscaleResponse{}, fmt.Errorf("failed to decode response: %w. Raw response: %s", err, excerpt(bodyBytes))
	}
	return response, nil
}

// decodeResponse rejects bodies that would otherwise decode to zero values, so that
// for example {"scale": true} is not read as a decision to scale to zero.
func decodeResponse(body []byte) (AutoscaleResponse, error) {
	var raw struct {
		Scale           *bool  `json:"scale"`
		DesiredReplicas *int32 `json:"desired_replicas"`
		DecisionID      string `json:"decision_id"`
		Reason          string `json:"reason"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return AutoscaleResponse{}, err
	}
	if raw.Scale == nil {
		return AutoscaleResponse{}, errors.New("missing scale")
	}
	response := AutoscaleResponse{Scale: *raw.Scale, DecisionID: raw.DecisionID, Reason: raw.Reason}
	if !response.Scale {
		return response, nil
	}
	if raw.DesiredReplicas == nil {
		return AutoscaleResponse{}, errors.New("missing desired_replicas")
	}
	if *raw.DesiredReplicas < 0 {
		return AutoscaleResponse{}, fmt.Errorf("desired_replicas must not be negative, got %d", *raw.DesiredReplicas)
	}
	response.DesiredReplicas = int(*raw.DesiredReplicas)
	return response, nil
}

type AutoscaleRequest struct {
	GameName        string `json:"game_name"`
	CurrentReplicas int    `json:"current_replicas"`
}

type AutoscaleResponse struct {
	Scale           bool `json:"scale"`
	DesiredReplicas int  `json:"desired_replicas"`
	// Optional, recorded on the autoscaler's status
	DecisionID string `json:"decision_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}
