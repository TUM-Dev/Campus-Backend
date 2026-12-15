// Package fcm sends push notifications via the Firebase Cloud Messaging HTTP v1 API.
package fcm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"golang.org/x/oauth2/google"
)

const messagingScope = "https://www.googleapis.com/auth/firebase.messaging"

// Message represents a single FCM notification addressed to a device registration token.
type Message struct {
	Token string
	Title string
	Body  string
	Data  map[string]string
}

// Sender sends push notifications; implementations may be mocked in tests.
type Sender interface {
	Send(ctx context.Context, msg Message) error
}

// Client sends messages over the FCM HTTP v1 REST API.
type Client struct {
	httpClient *http.Client
	endpoint   string
}

// Configured reports whether the backend is configured to send FCM notifications.
func Configured() bool {
	return os.Getenv("FIREBASE_PROJECT_ID") != "" && os.Getenv("FCM_ENABLED") == "true"
}

// NewFromEnv returns a configured FCM Client, or nil when FCM is disabled.
func NewFromEnv(ctx context.Context) (*Client, error) {
	if !Configured() {
		return nil, nil
	}
	return New(ctx, os.Getenv("FIREBASE_PROJECT_ID"))
}

// New uses the same application default credentials for cron jobs and one-off tests.
func New(ctx context.Context, project string) (*Client, error) {
	if project == "" {
		return nil, fmt.Errorf("FIREBASE_PROJECT_ID is required")
	}
	httpClient, err := google.DefaultClient(ctx, messagingScope)
	if err != nil {
		return nil, fmt.Errorf("initializing FCM OAuth client: %w", err)
	}
	httpClient.Timeout = 15 * time.Second
	endpoint := "https://fcm.googleapis.com/v1/projects/" + url.PathEscape(project) + "/messages:send"
	return &Client{httpClient: httpClient, endpoint: endpoint}, nil
}

// NewClient constructs a Client with an explicit HTTP client and endpoint (useful for tests).
func NewClient(httpClient *http.Client, endpoint string) *Client {
	return &Client{httpClient: httpClient, endpoint: endpoint}
}

type sendRequest struct {
	ValidateOnly bool        `json:"validate_only,omitempty"`
	Message      wireMessage `json:"message"`
}

type wireMessage struct {
	Token        string            `json:"token,omitempty"`
	Topic        string            `json:"topic,omitempty"`
	Notification *wireNotification `json:"notification,omitempty"`
	Data         map[string]string `json:"data,omitempty"`
}

type wireNotification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Send dispatches a single FCM notification.
func (c *Client) Send(ctx context.Context, msg Message) error {
	if c == nil {
		return nil
	}
	if msg.Token == "" {
		return fmt.Errorf("fcm token is empty")
	}
	payload := sendRequest{
		Message: wireMessage{
			Token: msg.Token,
			Notification: &wireNotification{
				Title: msg.Title,
				Body:  msg.Body,
			},
			Data: msg.Data,
		},
	}
	return c.post(ctx, payload)
}

// ValidateAccess checks project permissions without a device token or delivery.
// The topic is only ever used with FCM's validation flag.
func (c *Client) ValidateAccess(ctx context.Context) error {
	return c.post(ctx, sendRequest{
		ValidateOnly: true,
		Message: wireMessage{
			Topic:        "campus-backend-validate-only",
			Notification: &wireNotification{Title: "Campus App test", Body: "Checking FCM access."},
		},
	})
}

func (c *Client) post(ctx context.Context, payload sendRequest) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("fcm returned HTTP %d: %s", resp.StatusCode, string(body))
	}
	return nil
}
