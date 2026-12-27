package main

/*
#include <stdlib.h>
#include <stdint.h>
#include "dynamic_code_support.h"
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/cookiejar"
	"reflect"
	"sort"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/majd/ipatool/v2/internal/sap"
	"github.com/majd/ipatool/v2/internal/sap/assets"
	"github.com/majd/ipatool/v2/internal/sap/unicorn"
	"github.com/majd/ipatool/v2/internal/storeauth"
	"github.com/majd/ipatool/v2/pkg/appstore"
	"github.com/majd/ipatool/v2/pkg/http"
	"github.com/majd/ipatool/v2/pkg/util/operatingsystem"
)

type machine struct{ address string }

func (m machine) MacAddress() (string, error) { return m.address, nil }
func (machine) HomeDirectory() string         { return "" }
func (machine) ReadPassword(int) ([]byte, error) {
	return nil, errors.New("interactive input is managed by the iOS app")
}

type keychain map[string][]byte

func (k keychain) Get(key string) ([]byte, error) {
	value, ok := k[key]
	if !ok {
		return nil, errors.New("not saved")
	}
	return value, nil
}
func (k keychain) Set(key string, value []byte) error {
	if key == "account" {
		var account appstore.Account
		if err := json.Unmarshal(value, &account); err != nil {
			return err
		}
		account.Password = ""
		safe, err := json.Marshal(account)
		if err != nil {
			return err
		}
		value = safe
	}
	k[key] = value
	return nil
}
func (k keychain) Remove(key string) error { delete(k, key); return nil }

type jar struct{ *cookiejar.Jar }

func (jar) Save() error { return nil }

var (
	cookieJars   = make(map[string]*cookiejar.Jar)
	mutex        sync.Mutex
	pendingLogin *loginChallenge
)

var transferProgress struct {
	sync.Mutex
	received, total int64
}
var transferRunning atomic.Bool

func updateTransfer(received, total int64) {
	transferProgress.Lock()
	transferProgress.received, transferProgress.total = received, total
	transferProgress.Unlock()
}

//export IPAToolTransferProgress
func IPAToolTransferProgress(received, total *C.int64_t) {
	*received, *total = 0, 0
	if transferRunning.Load() {
		transferProgress.Lock()
		*received, *total = C.int64_t(transferProgress.received), C.int64_t(transferProgress.total)
		transferProgress.Unlock()
	}
}

// Exercise the same dynamically looked-up ARM64 engine used for Apple SAP.
// No credentials, Apple requests or persistent state are needed.
func checkRuntime() string {
	mode := C.ipalab_engine_backend()
	if mode != 0 && mode != 1 {
		return "login/unicorn-backend"
	}
	// TCI interprets data bytecode and never needs writable/executable pages.
	// Keep the original protection probe for builds linked to the JIT backend.
	if mode == 0 {
		probe := C.ipalab_dynamic_code_status()
		if probe.supported == 0 {
			return fmt.Sprintf("login/unicorn-executable-memory phase=%d errno=%d page=%d", int(probe.phase), int(probe.error_number), int(probe.page_size))
		}
	}
	engine, err := unicorn.New(context.Background())
	if err != nil {
		return "login/unicorn-link"
	}
	defer engine.Close()
	const start = 0x10000
	if engine.MemMap(start, 0x4000) != nil ||
		engine.MemWrite(start, []byte{0x40, 0x05, 0x80, 0xd2}) != nil ||
		engine.Start(start, start+4) != nil {
		return "login/unicorn-execution"
	}
	value, err := engine.RegRead(unicorn.RegX0)
	if err != nil || value != 42 {
		return "login/unicorn-execution"
	}
	return ""
}

func engineBackendName() string {
	if C.ipalab_engine_backend() == 1 {
		return "tci"
	}
	return "native-jit"
}

type loginChallenge struct {
	email, device string
	backend       appstore.AppStore
	state         keychain
}

type request struct {
	RuntimeAssets                                                          string
	Operation, Device, Email, Password, Code, Query, Path, Bundle, Version string
	ID                                                                     int64
	State                                                                  keychain
}
type response struct {
	Backend        string         `json:"backend,omitempty"`
	State          keychain       `json:"state,omitempty"`
	Apps           []appstore.App `json:"apps,omitempty"`
	Error          bool           `json:"error,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	Diagnostic     string         `json:"diagnostic,omitempty"`
	Versions       []string       `json:"versions,omitempty"`
	Latest         string         `json:"latest,omitempty"`
	DisplayVersion string         `json:"displayVersion,omitempty"`
}

func newBackend(device string, state keychain, reset bool) appstore.AppStore {
	cookies := cookieJars[device]
	if cookies == nil || reset {
		cookies, _ = cookiejar.New(nil)
		cookieJars[device] = cookies
	}
	return appstore.NewAppStore(appstore.Args{Keychain: state, CookieJar: jar{cookies},
		OperatingSystem: operatingsystem.New(), Machine: machine{device}})
}

func call(r request) response {
	state := r.State
	if state == nil {
		state = make(keychain)
	}
	out := response{State: state, Backend: engineBackendName()}
	finish := func(err error) response {
		if err != nil {
			out.Error = true
			out.Reason, out.Diagnostic = classify(r.Operation, err)
		}
		return out
	}
	var backend appstore.AppStore
	switch r.Operation {
	case "runtime-check", "assets-check", "sap-check", "provisioning-check", "login", "download", "acquire", "versions", "version-info":
		if issue := checkRuntime(); issue != "" {
			return response{Error: true, Reason: "runtime", Diagnostic: issue}
		}
		if r.Operation == "runtime-check" {
			return response{Backend: engineBackendName()}
		}
		if err := assets.ConfigureBundledDirectory(r.RuntimeAssets); err != nil {
			return finish(err)
		}
		if r.Operation == "assets-check" {
			_, err := assets.Load(context.Background())
			return finish(err)
		}
		if r.Operation == "sap-check" {
			// Public service setup and synthetic payload only. No account login.
			backend = newBackend("02:00:00:00:00:01", state, true)
			bag, err := backend.Bag(appstore.BagInput{})
			if err != nil {
				return finish(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()
			signer, err := sap.NewSigner(ctx, sap.Config{SetupURL: bag.SAPConfig.SetupURL, CertificateURL: bag.SAPConfig.CertificateURL, Version: bag.SAPConfig.Version, HardwareID: []byte{2, 0, 0, 0, 0, 1}})
			if err != nil {
				return finish(err)
			}
			defer signer.Close()
			_, err = signer.Sign([]byte("IPA Decrypt no-account SAP diagnostic"))
			return finish(err)
		}
		if r.Operation == "provisioning-check" {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			_, _, err := storeauth.AnisetteHeaders(ctx, storeauth.NewHTTPClient(nil), nil)
			return finish(err)
		}
	}
	switch r.Operation {
	case "login":
		if next := pendingLogin; r.Code != "" && next != nil && next.email == r.Email && next.device == r.Device {
			backend, state = next.backend, next.state
			out.State = state
		} else {
			backend = newBackend(r.Device, state, true)
		}
		pendingLogin = nil
		_, err := backend.Login(appstore.LoginInput{Email: r.Email, Password: r.Password, AuthCode: r.Code})
		if errors.Is(err, appstore.ErrAuthCodeRequired) {
			pendingLogin = &loginChallenge{r.Email, r.Device, backend, state}
		}
		return finish(err)
	case "cancel-login":
		pendingLogin = nil
		return response{}
	case "signout":
		if pendingLogin != nil && pendingLogin.device == r.Device {
			pendingLogin = nil
		}
		delete(cookieJars, r.Device)
		return response{}
	}
	backend = newBackend(r.Device, state, false)
	var account appstore.Account
	if data, ok := state["account"]; ok {
		_ = json.Unmarshal(data, &account)
	}
	if r.Operation == "search" {
		if id, err := strconv.ParseInt(r.Query, 10, 64); err == nil || r.Bundle != "" {
			app, err := backend.Lookup(appstore.LookupInput{Account: account, AppID: id, BundleID: r.Bundle, Platform: appstore.PlatformIPhone})
			if err == nil {
				out.Apps = []appstore.App{app.App}
			}
			if errors.Is(err, appstore.ErrAppNotFound) {
				err = nil
			}
			return finish(err)
		}
		found, err := backend.Search(appstore.SearchInput{Account: account, Term: r.Query, Limit: 25, Platform: appstore.PlatformIPhone})
		out.Apps = found.Results
		return finish(err)
	}
	if account.PasswordToken == "" {
		return finish(appstore.ErrPasswordTokenExpired)
	}
	app := appstore.App{ID: r.ID, BundleID: r.Bundle, Name: r.Query}
	if r.Operation == "versions" || r.Operation == "version-info" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if r.Operation == "versions" {
			list, err := backend.ListVersions(appstore.ListVersionsInput{Context: ctx, Account: account, App: app,
				Platform: appstore.PlatformIPhone})
			out.Versions, out.Latest = list.ExternalVersionIdentifiers, list.LatestExternalVersionID
			return finish(err)
		}
		info, err := backend.GetVersionMetadata(appstore.GetVersionMetadataInput{Context: ctx, Account: account, App: app,
			VersionID: r.Version, Platform: appstore.PlatformIPhone})
		out.DisplayVersion = info.DisplayVersion
		return finish(err)
	}
	if r.Operation == "acquire" {
		found, err := backend.Lookup(appstore.LookupInput{Account: account, AppID: r.ID, Platform: appstore.PlatformIPhone})
		if err != nil {
			return finish(err)
		}
		err = backend.Purchase(appstore.PurchaseInput{Account: account, App: found.App, Platform: appstore.PlatformIPhone})
		if err != nil {
			// Host/pod/storefront are not secrets; classify() extracts them
			// so a bare HTTP status (e.g. 404 from a stale pod host) can be
			// told apart from a region or endpoint problem in the log.
			host := "buy.itunes.apple.com"
			if account.Pod != "" {
				host = "p" + account.Pod + "-" + host
			}
			err = fmt.Errorf("purchase host=%s pod=%s sf=%s: %w", host, account.Pod, account.StoreFront, err)
		}
		return finish(err)
	}
	if r.Operation != "download" {
		return finish(errors.New("unknown operation"))
	}
	updateTransfer(0, 0)
	transferRunning.Store(true)
	defer func() {
		transferRunning.Store(false)
		updateTransfer(0, 0)
		resetTransferCancellation()
	}()
	ctx, endTransfer := beginTransferCancellation()
	defer endTransfer()
	ctx = appstore.WithTransferProgress(ctx, updateTransfer)
	downloaded, err := backend.Download(appstore.DownloadInput{Context: ctx, Account: account,
		App: app, OutputPath: r.Path, ExternalVersionID: r.Version, Platform: appstore.PlatformIPhone})
	if err == nil {
		err = backend.ReplicateSinf(appstore.ReplicateSinfInput{Sinfs: downloaded.Sinfs, PackagePath: downloaded.DestinationPath})
	}
	return finish(err)
}

var safeWireKey = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,48}$`)
var safeFailureCode = regexp.MustCompile(`^-?[0-9]{1,8}$`)
var safeHTTPStatus = regexp.MustCompile(`\bHTTP ([1-5][0-9]{2})(?:, ([1-5][0-9]{2}))?(?:, ([1-5][0-9]{2}))?`)
var safePurchaseHost = regexp.MustCompile(`purchase host=((?:p[0-9]{1,3}-)?buy\.itunes\.apple\.com) pod=([0-9]{0,3}) sf=([0-9]{1,6})`)

func classify(operation string, err error) (reason, diagnostic string) {
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled", operation + "/cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", operation + "/timeout"
	case errors.Is(err, appstore.ErrAuthCodeRequired):
		return "code", operation + "/2fa-required"
	case errors.Is(err, appstore.ErrLicenseRequired):
		return "license", operation + "/license"
	case errors.Is(err, appstore.ErrLicenseAlreadyExists):
		return "license-exists", operation + "/license Apple 5002"
	case errors.Is(err, appstore.ErrPasswordTokenExpired):
		return "expired", operation + "/session"
	}
	var commerce *appstore.CommerceFailure
	if errors.As(err, &commerce) {
		switch commerce.Code {
		case appstore.FailureTypeDeviceVerificationFailed:
			return "device-verification", operation + "/device-verification Apple 1008"
		case appstore.FailureTypeLicenseAlreadyExists:
			return "license-conflict", operation + "/license Apple 5002"
		}
	}
	// Include only allowlisted phase names and numeric wire codes.
	// Never pass the raw error, dialog, headers, cookies or request body to Swift.
	message := strings.ToLower(err.Error())
	stage := "request"
	switch {
	case strings.Contains(message, "bundled apple assets"):
		stage = "assets-bundle"
		for _, kind := range []string{"path", "configuration", "missing", "permission", "integrity", "read"} {
			if strings.Contains(message, "bundled apple assets "+kind) {
				stage += "-" + kind
				break
			}
		}
	case strings.Contains(message, "load apple sap assets"):
		stage = "sap-assets"
	case strings.Contains(message, "start apple sap runtime"):
		stage = "sap-runtime"
	case strings.Contains(message, "initialize apple sap session"):
		stage = "sap-initialize"
	case strings.Contains(message, "fetch sap certificate") || strings.Contains(message, "missing sign-sap-setup-cert"):
		stage = "sap-certificate"
	case strings.Contains(message, "create sap setup message") || strings.Contains(message, "sap setup entered"):
		stage = "sap-exchange"
	case strings.Contains(message, "exchange sap setup message") || strings.Contains(message, "complete sap setup") || strings.Contains(message, "sap setup completed") || strings.Contains(message, "missing sign-sap-setup-buffer"):
		stage = "sap-setup"
	case strings.Contains(message, "sign apple request"):
		stage = "sap-sign"
	case strings.Contains(message, "anisette assets"):
		stage = "provisioning-assets"
	case strings.Contains(message, "anisette runtime"):
		stage = "provisioning-runtime"
	case strings.Contains(message, "store provisioning") || strings.Contains(message, "amd proof") || strings.Contains(message, "machine action"):
		stage = "provisioning-store"
	case strings.Contains(message, "provision") || strings.Contains(message, "anisette"):
		stage = "provisioning"
	case strings.Contains(message, "bag") || strings.Contains(message, "endpoint"):
		stage = "endpoint"
	case strings.Contains(message, "sap") || strings.Contains(message, "signer"):
		stage = "sap"
	case strings.Contains(message, "verification") || strings.Contains(message, "2fa"):
		stage = "verification"
	}
	diagnostic = operation + "/" + stage
	var unexpected *http.UnexpectedResponseError
	if statuses := safeHTTPStatus.FindString(err.Error()); statuses != "" {
		diagnostic += " " + statuses
	} else if errors.As(err, &unexpected) && unexpected.StatusCode >= 100 && unexpected.StatusCode <= 599 {
		diagnostic += " HTTP " + strconv.Itoa(unexpected.StatusCode)
	}
	if m := safePurchaseHost.FindStringSubmatch(err.Error()); m != nil {
		diagnostic += " host=" + m[1] + " pod=" + m[2] + " sf=" + m[3]
	}
	if strings.Contains(err.Error(), "podless-retry") {
		diagnostic += " retry=podless"
	}
	// A non-plist error body (e.g. an HTML 404 from a stale pod host) is
	// captured as a snippet by the HTTP layer; surface it sanitized instead
	// of discarding everything but the status code.
	if errors.As(err, &unexpected) && unexpected.Snippet != "" {
		diagnostic += " body: " + sanitizeAppleMessage(unexpected.Snippet)
	}
	var result *appstore.Error
	failure := ""
	hasDialog := false
	dialogText := ""
	customerMessage := ""
	if errors.As(err, &result) {
		metadata := reflect.Indirect(reflect.ValueOf(result.Metadata))
		if metadata.IsValid() && metadata.Kind() == reflect.Struct {
			if v := metadata.FieldByName("StatusCode"); v.IsValid() && (v.Kind() == reflect.Int || v.Kind() == reflect.Int64) && v.Int() >= 100 && v.Int() <= 599 && !strings.Contains(diagnostic, " HTTP ") {
				diagnostic += " HTTP " + strconv.FormatInt(v.Int(), 10)
			}
			if v := metadata.FieldByName("RawKeys"); v.IsValid() && v.Kind() == reflect.Slice {
				keys := []string{}
				for i := 0; i < v.Len() && len(keys) < 40; i++ {
					if k := v.Index(i); k.Kind() == reflect.String && safeWireKey.MatchString(k.String()) {
						keys = append(keys, k.String())
					}
				}
				sort.Strings(keys)
				if len(keys) > 0 {
					diagnostic += " keys=[" + strings.Join(keys, ",") + "]"
				}
			}
			data := reflect.Indirect(metadata.FieldByName("Data"))
			if data.IsValid() && data.Kind() == reflect.Struct {
				if value := data.FieldByName("FailureType"); value.IsValid() && value.Kind() == reflect.String &&
					safeFailureCode.MatchString(value.String()) {
					failure = value.String()
					diagnostic += " Apple " + failure
				}
				if value := data.FieldByName("CustomerMessage"); value.IsValid() && value.Kind() == reflect.String {
					customerMessage = sanitizeAppleMessage(value.String())
				}
				if v := data.FieldByName("JingleDocType"); v.IsValid() && v.Kind() == reflect.String && safeWireKey.MatchString(v.String()) {
					diagnostic += " jingle=" + v.String()
				}
				if v := data.FieldByName("Status"); v.IsValid() && (v.Kind() == reflect.Int || v.Kind() == reflect.Int64) {
					diagnostic += " status=" + strconv.FormatInt(v.Int(), 10)
				}
				if dialog := data.FieldByName("Dialog"); dialog.IsValid() {
					hasDialog = !dialog.IsZero()
					dialogText = dialogMessage(dialog)
					if hasDialog {
						d := reflect.Indirect(dialog)
						if d.IsValid() && d.Kind() == reflect.Struct {
							present := []string{}
							for i := 0; i < d.NumField(); i++ {
								if !d.Field(i).IsZero() {
									present = append(present, d.Type().Field(i).Name)
								}
							}
							if len(present) > 0 {
								diagnostic += " dialogKeys=[" + strings.Join(present, ",") + "]"
							}
						}
					}
				}
			}
		}
	}
	// 2034/2042 mean the password token/session expired. Apple attaches a
	// "Sign In to the iTunes Store" dialog to that response, so this must
	// win over the dialog branch below: reason "expired" is what triggers
	// the Swift side's automatic re-login and single retry. Classifying it
	// as account-action left the stale token in place forever.
	if failure == "2034" || failure == "2042" {
		if dialogText != "" {
			diagnostic += " dialog: " + dialogText
		}
		return "expired", diagnostic
	}
	// Apple often returns an account-action dialog (payment method, terms,
	// age verification) with no numeric failureType. Surface its sanitized
	// title/explanation instead of a bare stage name, for every operation.
	if hasDialog {
		if dialogText != "" {
			diagnostic += " dialog: " + dialogText
		} else if customerMessage != "" {
			diagnostic += " dialog: " + customerMessage
		}
		return "account-action", diagnostic
	}
	if customerMessage != "" {
		diagnostic += " message: " + customerMessage
	}
	if operation != "login" {
		return "request", diagnostic
	}
	switch {
	case failure == "-5000":
		return "credentials", diagnostic
	case strings.Contains(message, "account is disabled"):
		return "disabled", diagnostic
	case hasDialog:
		return "account-action", diagnostic
	case stage == "verification":
		return "verification", diagnostic
	case strings.HasPrefix(stage, "assets-bundle"):
		return "bundled-assets", diagnostic
	case strings.HasPrefix(stage, "provisioning"):
		return "provisioning", diagnostic
	case strings.HasPrefix(stage, "sap"):
		return "sap", diagnostic
	case stage == "endpoint", strings.Contains(diagnostic, " HTTP "):
		return "endpoint", diagnostic
	default:
		var transport *http.TransportError
		if errors.As(err, &transport) || strings.Contains(message, "no such host") || strings.Contains(message, "timeout") {
			return "transport", diagnostic
		}
		return "login", diagnostic
	}
}


var (
	appleEmailPattern = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	appleURLPattern   = regexp.MustCompile(`https?://\S+`)
	appleTokenPattern = regexp.MustCompile(`\b[A-Za-z0-9_\-]{24,}\b`)
	appleDigitPattern = regexp.MustCompile(`\b[0-9]{7,}\b`)
)

// sanitizeAppleMessage makes an Apple-supplied dialog/customer message safe
// to show in the UI: no emails, URLs, token-like strings or long digit runs,
// collapsed whitespace, bounded length.
func sanitizeAppleMessage(text string) string {
	text = appleEmailPattern.ReplaceAllString(text, "[account]")
	text = appleURLPattern.ReplaceAllString(text, "[link]")
	text = appleTokenPattern.ReplaceAllString(text, "[redacted]")
	text = appleDigitPattern.ReplaceAllString(text, "[number]")
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > 240 {
		text = string(runes[:240]) + "…"
	}
	return text
}

// dialogMessage extracts message/explanation from a dialog value that may be
// a struct (login/purchase) or a map (download), sanitized for display.
func dialogMessage(dialog reflect.Value) string {
	dialog = reflect.Indirect(dialog)
	if !dialog.IsValid() {
		return ""
	}
	var parts []string
	add := func(value string) {
		if value = sanitizeAppleMessage(value); value != "" {
			parts = append(parts, value)
		}
	}
	switch dialog.Kind() {
	case reflect.Struct:
		for _, field := range []string{"Message", "Explanation"} {
			if value := dialog.FieldByName(field); value.IsValid() && value.Kind() == reflect.String {
				add(value.String())
			}
		}
	case reflect.Map:
		for _, key := range []string{"message", "explanation"} {
			if value := dialog.MapIndex(reflect.ValueOf(key)); value.IsValid() {
				if text, ok := value.Interface().(string); ok {
					add(text)
				}
			}
		}
	}
	return strings.Join(parts, " — ")
}

//export IPAToolCall
func IPAToolCall(input *C.char) *C.char {
	mutex.Lock()
	defer mutex.Unlock()
	var args request
	if input == nil {
		return C.CString(`{"error":true,"diagnostic":"bridge-input"}`)
	}
	if err := json.Unmarshal([]byte(C.GoString(input)), &args); err != nil {
		return C.CString(`{"error":true,"diagnostic":"bridge-input"}`)
	}
	result, err := json.Marshal(call(args))
	if err != nil {
		return C.CString(`{"error":true,"diagnostic":"bridge-output"}`)
	}
	return C.CString(string(result))
}

//export IPAToolFree
func IPAToolFree(allocated *C.char) { C.free(unsafe.Pointer(allocated)) }

func main() {}
