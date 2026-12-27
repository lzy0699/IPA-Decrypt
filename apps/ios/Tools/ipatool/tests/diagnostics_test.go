package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/majd/ipatool/v2/pkg/appstore"
	"github.com/majd/ipatool/v2/pkg/http"
)

func TestSAPFailureStages(t *testing.T) {
	cases := []struct{ source, stage string }{
		{"failed to initialize SAP action signer: load Apple SAP assets: unavailable", "sap-assets"},
		{"create SAP signer: start Apple SAP runtime: failed", "sap-runtime"},
		{"initialize Apple SAP session: failed", "sap-initialize"},
		{"fetch SAP certificate: connection failed", "sap-certificate"},
		{"Apple plist is missing sign-sap-setup-cert", "sap-certificate"},
		{"create SAP setup message: failed", "sap-exchange"},
		{"complete SAP setup: failed", "sap-setup"},
		{"sign Apple request: failed", "sap-sign"},
		{"create SAP signer: unknown failure", "sap"},
	}
	for _, c := range cases {
		reason, code := classify("login", errors.New(c.source+" email=private@example.com token=SECRET"))
		if reason != "sap" || code != "login/"+c.stage {
			t.Fatalf("stage %s: %s %s", c.stage, reason, code)
		}
		if strings.Contains(code, "SECRET") || strings.Contains(code, "private") {
			t.Fatal("raw error leaked")
		}
	}
	reason, code := classify("login", errors.New("fetch SAP certificate: HTTP 503 token=SECRET"))
	if reason != "sap" || code != "login/sap-certificate HTTP 503" {
		t.Fatalf("numeric status: %s %s", reason, code)
	}
}

func TestBundledAssetFailureStages(t *testing.T) {
	for _, kind := range []string{"path", "configuration", "missing", "permission", "integrity", "read"} {
		reason, code := classify("login", errors.New("load anisette assets: bundled Apple assets "+kind+": private/path token=SECRET"))
		if reason != "bundled-assets" || code != "login/assets-bundle-"+kind {
			t.Fatalf("unexpected redacted result: %s %s", reason, code)
		}
	}
}

func TestIOSAcquireDiagnostics(t *testing.T) {
	withFailureType := func(code string) error {
		return appstore.NewErrorWithMetadata(
			errors.New("Apple returned private@example.invalid token=SECRET"),
			struct{ Data struct{ FailureType string } }{struct{ FailureType string }{code}})
	}
	cases := []struct {
		name               string
		input              error
		reason, diagnostic string
	}{
		{"numeric failure type", withFailureType("9610"), "request", "acquire/request Apple 9610"},
		{"wrapped failure type", fmt.Errorf("failed to purchase item: %w", withFailureType("2059")), "request", "acquire/request Apple 2059"},
		{"http status", errors.New("acquire failed: HTTP 503 private@example.invalid token=SECRET"), "request", "acquire/request HTTP 503"},
		{"raw error is excluded", errors.New("private@example.invalid token=SECRET"), "request", "acquire/request"},
	}
	for _, test := range cases {
		reason, detail := classify("acquire", test.input)
		if reason != test.reason || detail != test.diagnostic {
			t.Fatalf("%s: got %q %q; expected %q %q", test.name, reason, detail, test.reason, test.diagnostic)
		}
		for _, forbidden := range []string{"example.invalid", "SECRET", "private"} {
			if strings.Contains(detail, forbidden) {
				t.Fatalf("%s: diagnostic leaked raw error text: %q", test.name, detail)
			}
		}
	}
}

func TestAcquireDialogDiagnostics(t *testing.T) {
	type dialog struct{ Message, Explanation string }
	withDialog := func(d dialog, customer string) error {
		var metadata struct {
			Data struct {
				FailureType     string
				CustomerMessage string
				Dialog          dialog
			}
		}
		metadata.Data.Dialog = d
		metadata.Data.CustomerMessage = customer
		return appstore.NewErrorWithMetadata(errors.New("account action required"), metadata)
	}
	cases := []struct {
		name               string
		input              error
		reason, diagnostic string
	}{
		{"dialog without code", withDialog(dialog{"Verification Required", "Tap Continue to verify your payment method."}, ""),
			"account-action", "acquire/request dialogKeys=[Message,Explanation] dialog: Verification Required — Tap Continue to verify your payment method."},
		{"dialog sanitizes account and link", withDialog(dialog{"Sign in", "Account private@example.invalid must agree at https://example.invalid/terms?token=SECRETSECRETSECRETSECRET"}, ""),
			"account-action", "acquire/request dialogKeys=[Message,Explanation] dialog: Sign in — Account [account] must agree at [link]"},
		{"customer message only", withDialog(dialog{}, "This item is not available in your country."),
			"request", "acquire/request message: This item is not available in your country."},
	}
	for _, test := range cases {
		reason, detail := classify("acquire", test.input)
		if reason != test.reason || detail != test.diagnostic {
			t.Fatalf("%s: got %q %q; expected %q %q", test.name, reason, detail, test.reason, test.diagnostic)
		}
		for _, forbidden := range []string{"example.invalid", "SECRET", "private"} {
			if strings.Contains(detail, forbidden) {
				t.Fatalf("%s: diagnostic leaked raw text: %q", test.name, detail)
			}
		}
	}
	// Session-expired codes carry a sign-in dialog but must classify as
	// expired so the app re-logins and retries instead of showing an
	// account-action prompt with the stale token still in place.
	for _, code := range []string{"2034", "2042"} {
		var expired struct {
			Data struct {
				FailureType string
				Dialog      dialog
			}
		}
		expired.Data.FailureType = code
		expired.Data.Dialog = dialog{"Sign In to the iTunes Store", "If you have an Apple Account, sign in."}
		reason, detail := classify("acquire", appstore.NewErrorWithMetadata(errors.New("account action required"), expired))
		want := "acquire/request Apple " + code + " dialogKeys=[Message,Explanation] dialog: Sign In to the iTunes Store — If you have an Apple Account, sign in."
		if reason != "expired" || detail != want {
			t.Fatalf("expired %s: got %q %q; expected expired %q", code, reason, detail, want)
		}
	}
	// Download-style dialog arrives as a map.
	var metadata struct {
		Data struct {
			FailureType string
			Dialog      map[string]interface{}
		}
	}
	metadata.Data.Dialog = map[string]interface{}{"message": "Account Locked", "explanation": "Reset the account to continue."}
	reason, detail := classify("download", appstore.NewErrorWithMetadata(errors.New("x"), metadata))
	if reason != "account-action" || detail != "download/request dialog: Account Locked — Reset the account to continue." {
		t.Fatalf("map dialog: got %q %q", reason, detail)
	}
}

func TestAcquireDeepDiagnostics(t *testing.T) {
	var metadata struct {
		StatusCode int
		RawKeys    []string
		Data       struct {
			FailureType     string
			CustomerMessage string
			JingleDocType   string
			Status          int
		}
	}
	metadata.StatusCode = 200
	metadata.RawKeys = []string{"status", "jingleDocType", "action", "metrics"}
	metadata.Data.JingleDocType = "purchaseFailure"
	metadata.Data.Status = -1
	reason, detail := classify("acquire", appstore.NewErrorWithMetadata(errors.New("failed to purchase app"), metadata))
	want := "acquire/request HTTP 200 keys=[action,jingleDocType,metrics,status] jingle=purchaseFailure status=-1"
	if reason != "request" || detail != want {
		t.Fatalf("deep diagnostic: got %q %q; expected %q", reason, detail, want)
	}
}

func TestAcquireHTTP404Diagnostics(t *testing.T) {
	// A stale pod host answers buyProduct with an HTML 404; the diagnostic
	// must carry host/pod/storefront and the sanitized body snippet.
	err := fmt.Errorf("purchase host=p35-buy.itunes.apple.com pod=35 sf=143465-19,29: %w",
		&http.UnexpectedResponseError{StatusCode: 404, Snippet: "Not Found private@example.invalid"})
	reason, detail := classify("acquire", err)
	want := "acquire/request HTTP 404 host=p35-buy.itunes.apple.com pod=35 sf=143465 body: Not Found [account]"
	if reason != "request" || detail != want {
		t.Fatalf("404 diagnostic: got %q %q; expected %q", reason, detail, want)
	}
	retry := fmt.Errorf("purchase host=p35-buy.itunes.apple.com pod=35 sf=143465: podless-retry: %w",
		&http.UnexpectedResponseError{StatusCode: 404, Snippet: "Not Found"})
	reason, detail = classify("acquire", retry)
	want = "acquire/request HTTP 404 host=p35-buy.itunes.apple.com pod=35 sf=143465 retry=podless body: Not Found"
	if reason != "request" || detail != want {
		t.Fatalf("404 retry diagnostic: got %q %q; expected %q", reason, detail, want)
	}
}
