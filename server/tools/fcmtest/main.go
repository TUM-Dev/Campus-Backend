// Command fcmtest checks Firebase access without starting the backend or its cron jobs.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/TUM-Dev/Campus-Backend/server/internal/fcm"
)

func main() {
	send := flag.Bool("send", false, "send one test notification to the FCM registration token on stdin")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("unexpected argument. Use stdin for the test device token.")
	}
	var token string
	if *send {
		if _, err := fmt.Fscanln(os.Stdin, &token); err != nil || token == "" {
			log.Fatal("provide one test device registration token on stdin")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := fcm.New(ctx, os.Getenv("FIREBASE_PROJECT_ID"))
	if err != nil {
		log.Fatal(err)
	}
	if !*send {
		if err := client.ValidateAccess(ctx); err != nil {
			log.Fatal(err)
		}
		fmt.Println("FCM validated the request. No notification was sent.")
		return
	}
	if err := client.Send(ctx, fcm.Message{
		Token: token,
		Title: "Campus App test",
		Body:  "This is a test notification from Campus Backend.",
	}); err != nil {
		log.Fatal(strings.ReplaceAll(err.Error(), token, "[redacted]"))
	}
	fmt.Println("FCM accepted one test notification. Check the test device.")
}
