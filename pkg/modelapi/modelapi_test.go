package modelapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const catalogJSON = `{"models":[
 {"id":"qwen3-tts","name":"Qwen3 TTS","category":"speech","status":"live","tagline":"t","provider":"Qwen",
  "price":{"unit":"1M characters","micros_per_unit":15000000},"first_audio_p95_ms":44,"sample_rate_hz":24000,
  "max_input_characters":20,"voices":[{"id":"aiden","name":"Aiden"}],"languages":["English"],"upstream":"%s/"},
 {"id":"omni","name":"Omni","category":"speech_to_speech","status":"preview","tagline":"t","provider":"Qwen",
  "price":{"unit":"session minute","micros_per_unit":60000}}]}`

func testCatalog(t *testing.T, upstream string) *Catalog {
	t.Helper()
	c, err := ParseCatalog(strings.NewReader(fmt.Sprintf(catalogJSON, upstream)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParseCatalogHidesUpstreamAndRejectsBadEntries(t *testing.T) {
	c := testCatalog(t, "http://engine.internal:8000")
	pub := c.Public()
	if len(pub) != 2 || pub[0].Upstream != "" || pub[1].Voices == nil || pub[0].Endpoint != "/v1/audio/speech" {
		t.Fatalf("public %+v", pub)
	}
	m, _ := c.Model("qwen3-tts")
	if m.Upstream != "http://engine.internal:8000" || !m.Invocable() {
		t.Fatalf("model %+v", m)
	}
	if omni, _ := c.Model("omni"); omni.Invocable() {
		t.Fatal("preview model is invocable")
	}
	bad := map[string]string{
		"empty":          `{"models":[]}`,
		"unknown field":  `{"models":[{"id":"a","name":"A","category":"speech","status":"preview","x":1}]}`,
		"bad id":         `{"models":[{"id":"A B","name":"A","category":"speech","status":"preview"}]}`,
		"bad category":   `{"models":[{"id":"a","name":"A","category":"video","status":"preview"}]}`,
		"live unpriced":  `{"models":[{"id":"a","name":"A","category":"speech","status":"live","sample_rate_hz":1,"max_input_characters":1,"upstream":"http://x"}]}`,
		"upstream creds": `{"models":[{"id":"a","name":"A","category":"speech","status":"live","price":{"unit":"1M characters","micros_per_unit":1},"sample_rate_hz":1,"max_input_characters":1,"upstream":"http://u:p@x"}]}`,
		"duplicate":      `{"models":[{"id":"a","name":"A","category":"speech","status":"preview"},{"id":"a","name":"A","category":"speech","status":"preview"}]}`,
	}
	for name, doc := range bad {
		if _, err := ParseCatalog(strings.NewReader(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCostRoundsUpToWholeMicros(t *testing.T) {
	m := Model{Price: &Price{Unit: PerMillionCharacters, MicrosPerUnit: 15_000_000}}
	for chars, want := range map[int]int64{0: 0, 1: 15, 71: 1065, 1_000_000: 15_000_000} {
		if got := m.CostMicros(chars); got != want {
			t.Errorf("%d chars: %d, want %d", chars, got, want)
		}
	}
	if got := (Model{Price: &Price{Unit: PerMillionCharacters, MicrosPerUnit: 1}}).CostMicros(1); got != 1 {
		t.Errorf("sub-micro cost rounded to %d", got)
	}
}

func TestDecodeSpeech(t *testing.T) {
	c := testCatalog(t, "http://engine")
	req, m, chars, err := DecodeSpeech(strings.NewReader(`{"model":"qwen3-tts","input":"  héllo  "}`), c, "")
	if err != nil || m.ID != "qwen3-tts" || chars != 5 || req.Input != "héllo" || req.Voice != "aiden" {
		t.Fatalf("decode %+v %d %v", req, chars, err)
	}
	if _, _, _, err := DecodeSpeech(strings.NewReader(`{"input":"hi","language":"english"}`), c, "qwen3-tts"); err != nil {
		t.Fatalf("path model: %v", err)
	}
	cases := map[string]struct {
		body, path string
		status     int
	}{
		"not json":       {`hi`, "", 400},
		"extra field":    {`{"model":"qwen3-tts","input":"hi","speed":2}`, "", 400},
		"no model":       {`{"input":"hi"}`, "", 400},
		"unknown model":  {`{"model":"nope","input":"hi"}`, "", 404},
		"preview model":  {`{"model":"omni","input":"hi"}`, "", 409},
		"empty input":    {`{"model":"qwen3-tts","input":"   "}`, "", 400},
		"too long":       {`{"model":"qwen3-tts","input":"123456789012345678901"}`, "", 400},
		"unknown voice":  {`{"model":"qwen3-tts","input":"hi","voice":"zed"}`, "", 400},
		"language":       {`{"model":"qwen3-tts","input":"hi","language":"Klingon"}`, "", 400},
		"model mismatch": {`{"model":"omni","input":"hi"}`, "qwen3-tts", 400},
	}
	for name, tc := range cases {
		_, _, _, err := DecodeSpeech(strings.NewReader(tc.body), c, tc.path)
		var re *RequestError
		if !errors.As(err, &re) || re.Status != tc.status {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestProxyStreamsAndMeasuresAudio(t *testing.T) {
	var got map[string]any
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(testSpeechWAVHeader(48000))
		for range 3 {
			_, _ = w.Write(make([]byte, 16_000)) // 8000 samples
			w.(http.Flusher).Flush()
		}
	}))
	defer engine.Close()
	c := testCatalog(t, engine.URL)
	req, m, _, err := DecodeSpeech(strings.NewReader(`{"model":"qwen3-tts","input":"hello"}`), c, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	res, err := Proxy{}.Speech(t.Context(), rec, m, req)
	if err != nil || !res.Delivered || res.Bytes != 44+48_000 || res.Audio != time.Second {
		t.Fatalf("result %+v %v", res, err)
	}
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "audio/wav" || !rec.Flushed {
		t.Fatalf("response %d %v flushed=%v", rec.Code, rec.Header(), rec.Flushed)
	}
	if _, has := got["model"]; has || got["input"] != "hello" || got["voice"] != "aiden" || got["stream"] != true || got["response_format"] != "wav" {
		t.Fatalf("engine got %v", got)
	}
}

func TestProxyPreservesRefusalWithoutWritingAudio(t *testing.T) {
	for _, tc := range []struct {
		status int
		retry  string
		delay  int
	}{
		{429, "7", 7}, {503, "", 1}, {422, "", 1}, {500, "", 1}, {429, "99999", 60}, {503, "invalid internal detail", 1}, {429, "-1", 1},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.status, tc.retry), func(t *testing.T) {
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", tc.retry)
				http.Error(w, "private engine detail", tc.status)
			}))
			defer engine.Close()
			m, _ := testCatalog(t, engine.URL).Model("qwen3-tts")
			rec := httptest.NewRecorder()
			result, err := (Proxy{}).Speech(t.Context(), rec, m, SpeechRequest{Input: "hello"})
			var refused *UpstreamError
			if !errors.Is(err, ErrUpstream) || !errors.As(err, &refused) || refused.Status != tc.status || refused.RetryAfter != tc.delay || result.Delivered || result.Bytes != 0 {
				t.Fatalf("refusal: %+v %v", result, err)
			}
			if rec.Body.Len() != 0 || len(rec.Header()) != 0 || strings.Contains(err.Error(), "private engine detail") {
				t.Fatal("engine refusal leaked to audio response")
			}
		})
	}
}

func TestProxyEngineFailureWritesNothing(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "internal secret detail", http.StatusInternalServerError)
	}))
	c := testCatalog(t, engine.URL)
	m, _ := c.Model("qwen3-tts")
	rec := httptest.NewRecorder()
	if _, err := (Proxy{}).Speech(t.Context(), rec, m, SpeechRequest{Input: "hi"}); !errors.Is(err, ErrUpstream) {
		t.Fatalf("status failure: %v", err)
	}
	if rec.Body.Len() != 0 || len(rec.Header()) != 0 {
		t.Fatalf("wrote %q %v", rec.Body.String(), rec.Header())
	}
	engine.Close()
	if _, err := (Proxy{}).Speech(t.Context(), httptest.NewRecorder(), m, SpeechRequest{Input: "hi"}); !errors.Is(err, ErrUpstream) {
		t.Fatalf("unreachable: %v", err)
	}
}

func TestProxyCutStreamIsNotDelivered(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100000")
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(append(testSpeechWAVHeader(99956), make([]byte, 956)...))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler) // the engine dies mid-stream
	}))
	defer engine.Close()
	m, _ := testCatalog(t, engine.URL).Model("qwen3-tts")
	res, err := Proxy{}.Speech(t.Context(), httptest.NewRecorder(), m, SpeechRequest{Input: "hi"})
	if err == nil || res.Delivered {
		t.Fatalf("cut stream delivered: %+v %v", res, err)
	}
}

func sign(secret string, at time.Time, payload []byte) string {
	t := fmt.Sprint(at.Unix())
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(t + "."))
	mac.Write(payload)
	return "t=" + t + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestStripeCheckoutSendsAmountAndReturnAddress(t *testing.T) {
	var form map[string][]string
	var auth, idem string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, idem = r.Header.Get("Authorization"), r.Header.Get("Idempotency-Key")
		_ = r.ParseForm()
		form = r.PostForm
		_, _ = io.WriteString(w, `{"id":"cs_test_1","url":"https://checkout.stripe.com/c/pay/cs_test_1"}`)
	}))
	defer fake.Close()
	s, err := NewStripe(StripeConfig{SecretKey: "sk_test_x", WebhookSecret: "whsec_x", APIBase: fake.URL, ConsoleOrigin: "https://console.semafore.app"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	url, err := s.Checkout(t.Context(), "org_1", 25_000_000, "idem-1")
	if err != nil || url != "https://checkout.stripe.com/c/pay/cs_test_1" {
		t.Fatalf("checkout %q %v", url, err)
	}
	if auth != "Bearer sk_test_x" || idem != "idem-1" || form["line_items[0][price_data][unit_amount]"][0] != "2500" ||
		form["metadata[org]"][0] != "org_1" || form["success_url"][0] != "https://console.semafore.app/org_1/billing?topup=success" {
		t.Fatalf("sent auth=%q idem=%q form=%v", auth, idem, form)
	}
	for _, amount := range []int64{4_990_000, 1_000_010_000, 5_000_001} {
		if _, err := s.Checkout(t.Context(), "org_1", amount, ""); err == nil {
			t.Errorf("amount %d accepted", amount)
		}
	}
	if _, err := NewStripe(StripeConfig{SecretKey: "sk", WebhookSecret: "wh", ConsoleOrigin: "https://x/path"}, nil); err == nil {
		t.Error("console origin with a path accepted")
	}
	if _, err := NewStripe(StripeConfig{ConsoleOrigin: "https://x"}, nil); err == nil {
		t.Error("missing keys accepted")
	}
}

func TestStripeCheckoutRefusesForeignPaymentPage(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"cs_1","url":"https://evil.example/pay"}`)
	}))
	defer fake.Close()
	s, _ := NewStripe(StripeConfig{SecretKey: "sk", WebhookSecret: "wh", APIBase: fake.URL, ConsoleOrigin: "https://c"}, nil)
	if _, err := s.Checkout(context.Background(), "org_1", 10_000_000, ""); err == nil {
		t.Fatal("foreign payment page accepted")
	}
}

func TestStripeWebhook(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, _ := NewStripe(StripeConfig{SecretKey: "sk", WebhookSecret: "whsec_test", ConsoleOrigin: "https://c"}, nil)
	s.now = func() time.Time { return now }
	event := func(typ, status, currency string, cents int64) []byte {
		return fmt.Appendf(nil, `{"type":%q,"data":{"object":{"id":"cs_1","payment_status":%q,"amount_total":%d,"currency":%q,"metadata":{"org":"org_1"}}}}`, typ, status, cents, currency)
	}
	paid := event("checkout.session.completed", "paid", "usd", 2500)
	p, ok, err := s.ParseWebhook(paid, sign("whsec_test", now, paid))
	if err != nil || !ok || p != (Payment{Org: "org_1", Amount: 25_000_000, Ref: "stripe:cs_1"}) {
		t.Fatalf("paid %+v %v %v", p, ok, err)
	}
	rejected := map[string]string{
		"wrong secret": sign("whsec_other", now, paid),
		"stale":        sign("whsec_test", now.Add(-6*time.Minute), paid),
		"malformed":    "v1=abc",
	}
	for name, header := range rejected {
		if _, _, err := s.ParseWebhook(paid, header); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := s.ParseWebhook(append(paid, ' '), sign("whsec_test", now, paid)); err == nil {
		t.Error("tampered payload accepted")
	}
	ignored := [][]byte{
		event("payment_intent.succeeded", "paid", "usd", 2500),
		event("checkout.session.completed", "unpaid", "usd", 2500),
		event("checkout.session.completed", "paid", "eur", 2500),
		event("checkout.session.completed", "paid", "usd", 200_000),
	}
	for i, body := range ignored {
		if _, ok, err := s.ParseWebhook(body, sign("whsec_test", now, body)); ok || err != nil {
			t.Errorf("event %d granted: ok=%v err=%v", i, ok, err)
		}
	}
}

func testSpeechWAVHeader(bytes uint32) []byte {
	h := make([]byte, 44)
	copy(h, "RIFF")
	binary.LittleEndian.PutUint32(h[4:8], bytes+36)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:20], 16)
	binary.LittleEndian.PutUint16(h[20:22], 1)
	binary.LittleEndian.PutUint16(h[22:24], 1)
	binary.LittleEndian.PutUint32(h[24:28], 24000)
	binary.LittleEndian.PutUint32(h[28:32], 48000)
	binary.LittleEndian.PutUint16(h[32:34], 2)
	binary.LittleEndian.PutUint16(h[34:36], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], bytes)
	return h
}
