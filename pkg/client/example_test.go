package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/zeayush/notification-system-go/pkg/client"
)

// A send from an outbox: retry later with the same key on a retryable
// error, give up on a permanent one.
func ExampleClient_Send() {
	c, err := client.New("https://notify.example.com", "nsk_…", client.WithUserAgent("hotel-backend/1.4"))
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := c.Send(ctx, client.Notification{
		IdempotencyKey: "booking-R-8F3K2Q-confirmed",
		Kind:           "booking_confirmed",
		Channels:       []string{client.ChannelEmail, client.ChannelSMS},
		To:             client.Recipient{UserID: "guest_42"},
		Data: map[string]any{
			"reservation_id": "R-8F3K2Q",
			"check_in":       "2027-01-24",
			"amount_paise":   845000,
		},
	})
	var apiErr *client.APIError
	switch {
	case errors.Is(err, client.ErrPermanent):
		fmt.Println("give up and alert:", err)
	case errors.As(err, &apiErr):
		fmt.Println("retry later with the same key, after", apiErr.RetryAfter)
	case err != nil:
		fmt.Println("retry later with the same key:", err)
	default:
		for _, d := range res.Deliveries {
			fmt.Println(d.Channel, d.Status, d.Reason)
		}
	}
}
