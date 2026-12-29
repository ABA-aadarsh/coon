package chats

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestDecodeServerFrameValidKinds(t *testing.T) {
	roomID := "room-1"
	alice := newTestIdentity(t)
	bob := newTestIdentity(t)
	keyB := makeKeyAnnouncement(t, roomID, "user-b", bob)

	t.Run("hello", func(t *testing.T) {
		raw := buildHelloRaw(t, roomID,
			helloMember{UserID: "user-a", Name: "Alice", Role: "creator", ConnID: "conn-a"},
			[]helloMember{
				{UserID: "user-a", Name: "Alice", Role: "creator", ConnID: "conn-a"},
				{UserID: "user-b", Name: "Bob", Role: "member", ConnID: "conn-b", Key: &keyB},
			})
		frame, err := decodeServerFrame(raw)
		if err != nil {
			t.Fatalf("decode hello: %v", err)
		}
		h := frame.(*helloFrame)
		if h.RoomID != roomID || len(h.Members) != 2 || h.Members[1].Key == nil {
			t.Errorf("hello = %+v", h)
		}
	})

	t.Run("presence.join", func(t *testing.T) {
		raw := marshalJSON(t, presenceJoinFrame{V: 1, Type: "presence.join", Member: memberInfo{UserID: "u", Name: "U", Role: "member", ConnID: "c"}})
		frame, err := decodeServerFrame(raw)
		if err != nil || frame.frameType() != "presence.join" {
			t.Fatalf("decode presence.join: %v, frame %v", err, frame)
		}
	})

	t.Run("presence.key", func(t *testing.T) {
		raw := marshalJSON(t, presenceKeyFrame{V: 1, Type: "presence.key", UserID: "user-b", ConnID: "conn-b", Key: keyB})
		frame, err := decodeServerFrame(raw)
		if err != nil || frame.frameType() != "presence.key" {
			t.Fatalf("decode presence.key: %v", err)
		}
	})

	t.Run("presence.leave", func(t *testing.T) {
		for _, reason := range []string{"left", "replaced", "removed", "closed", "expired"} {
			raw := marshalJSON(t, presenceLeaveFrame{V: 1, Type: "presence.leave", UserID: "u", ConnID: "c", Reason: reason})
			if _, err := decodeServerFrame(raw); err != nil {
				t.Errorf("reason %s rejected: %v", reason, err)
			}
		}
	})

	t.Run("msg", func(t *testing.T) {
		frame := buildServerMsg(t, roomID, "user-b", "conn-b", bob,
			[]testRecipient{{userID: "user-a", hpkePub: alice.HPKEPub}},
			0, 100, fixedMsgID(1), []byte("hi"))
		raw, err := decodeServerFrame(marshalJSON(t, frame))
		if err != nil {
			t.Fatalf("decode msg: %v", err)
		}
		got := raw.(*serverMsgFrame)
		dm, err := decodeMessage(got)
		if err != nil || len(dm.to) != 1 || dm.to[0].userID != "user-a" {
			t.Fatalf("decoded message = %+v, %v", dm, err)
		}
	})

	t.Run("ack", func(t *testing.T) {
		raw := marshalJSON(t, ackFrame{V: 1, Type: "ack", MsgID: fixedMsgID(2), At: 5})
		if _, err := decodeServerFrame(raw); err != nil {
			t.Fatalf("decode ack: %v", err)
		}
	})

	t.Run("room.closed", func(t *testing.T) {
		for _, reason := range []string{"closed", "expired"} {
			raw := marshalJSON(t, roomClosedFrame{V: 1, Type: "room.closed", Reason: reason})
			if _, err := decodeServerFrame(raw); err != nil {
				t.Errorf("reason %s rejected: %v", reason, err)
			}
		}
	})

	t.Run("error", func(t *testing.T) {
		for _, code := range []string{
			"BAD_FRAME", "UNSUPPORTED_VERSION", "NOT_A_MEMBER", "RECIPIENT_UNAVAILABLE",
			"RATE_LIMITED", "TOO_LARGE", "ROOM_CLOSED", "INTERNAL_ERROR",
		} {
			ref := "m"
			raw := marshalJSON(t, errorFrame{V: 1, Type: "error", Code: code, Message: "fixed sentence", Ref: &ref})
			if _, err := decodeServerFrame(raw); err != nil {
				t.Errorf("code %s rejected: %v", code, err)
			}
		}
	})
}

func TestDecodeServerFrameRejectsBasic(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		want error
	}{
		{name: "empty", raw: nil, want: errBadFrame},
		{name: "invalid utf8", raw: []byte{0xff, 0xfe}, want: errBadFrame},
		{name: "oversized", raw: make([]byte, MaxFrameBytes+1), want: errFrameTooLarge},
		{name: "not json", raw: []byte("not json"), want: errBadFrame},
		{name: "missing v", raw: []byte(`{"type":"ack","msgId":"` + fixedMsgID(1) + `","at":0}`), want: errUnsupportedVersion},
		{name: "wrong v", raw: []byte(`{"v":2,"type":"ack","msgId":"` + fixedMsgID(1) + `","at":0}`), want: errUnsupportedVersion},
		{name: "string v", raw: []byte(`{"v":"1","type":"ack","msgId":"` + fixedMsgID(1) + `","at":0}`), want: errBadFrame},
		{name: "missing type", raw: []byte(`{"v":1}`), want: errBadFrame},
		{name: "unknown type", raw: []byte(`{"v":1,"type":"ping"}`), want: errBadFrame},
		{name: "trailing json", raw: []byte(`{"v":1,"type":"room.closed","reason":"closed"}{"v":1}`), want: errBadFrame},
		{name: "unknown key", raw: []byte(`{"v":1,"type":"room.closed","reason":"closed","extra":true}`), want: errBadFrame},
		{name: "room.closed bad reason", raw: []byte(`{"v":1,"type":"room.closed","reason":"oops"}`), want: errBadFrame},
		{name: "ack bad msgId length", raw: []byte(`{"v":1,"type":"ack","msgId":"AAAA","at":0}`), want: errBadFrame},
		{name: "ack negative at", raw: []byte(`{"v":1,"type":"ack","msgId":"` + fixedMsgID(1) + `","at":-1}`), want: errBadFrame},
		{name: "presence.leave bad reason", raw: []byte(`{"v":1,"type":"presence.leave","userId":"u","connId":"c","reason":"gone"}`), want: errBadFrame},
		{name: "presence.join missing user", raw: []byte(`{"v":1,"type":"presence.join","member":{"userId":"","name":"x","role":"member","connId":"c"}}`), want: errBadFrame},
		{name: "error unknown code", raw: []byte(`{"v":1,"type":"error","code":"NOPE","message":"x"}`), want: errBadFrame},
		{name: "error empty message", raw: []byte(`{"v":1,"type":"error","code":"BAD_FRAME","message":""}`), want: errBadFrame},
		{name: "error long message", raw: []byte(`{"v":1,"type":"error","code":"BAD_FRAME","message":"` + strings.Repeat("x", 257) + `"}`), want: errBadFrame},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeServerFrame(tt.raw)
			if !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestDecodeKeyAnnouncementStrict(t *testing.T) {
	id := newTestIdentity(t)
	valid := makeKeyAnnouncement(t, "room-1", "u", id)
	if _, err := valid.decode(); err != nil {
		t.Fatalf("valid announcement rejected: %v", err)
	}
	mutations := []struct {
		name string
		fn   func(k *keyAnnouncement)
	}{
		{name: "padded sid", fn: func(k *keyAnnouncement) { k.Sid += "=" }},
		{name: "short hpke key", fn: func(k *keyAnnouncement) { k.HPKEPub = "AAAA" }},
		{name: "standard alphabet", fn: func(k *keyAnnouncement) { k.HPKEPub = strings.Repeat("+", 43) }},
		{name: "non canonical trailing bits", fn: func(k *keyAnnouncement) { k.Sid = strings.Repeat("A", 21) + "B" }},
		{name: "short sig", fn: func(k *keyAnnouncement) { k.Sig = encodeBase64URL(make([]byte, 63)) }},
		{name: "empty sigPub", fn: func(k *keyAnnouncement) { k.SigPub = "" }},
	}
	for _, tt := range mutations {
		t.Run(tt.name, func(t *testing.T) {
			k := valid
			tt.fn(&k)
			if _, err := k.decode(); err == nil {
				t.Error("mutated announcement decoded successfully")
			}
		})
	}
}

func TestValidateHelloRejects(t *testing.T) {
	id := newTestIdentity(t)
	key := makeKeyAnnouncement(t, "room-1", "user-b", id)
	base := func() helloFrame {
		return helloFrame{
			V:         1,
			Type:      "hello",
			RoomID:    "room-1",
			ExpiresAt: 1000,
			You:       memberInfo{UserID: "user-a", Name: "Alice", Role: "creator", ConnID: "conn-a"},
			Members: []helloMember{
				{UserID: "user-b", Name: "Bob", Role: "member", ConnID: "conn-b", Key: &key},
			},
			MaxPlaintextBytes: 8192,
			MaxMembers:        8,
		}
	}
	if err := validateHello(func() *helloFrame { h := base(); return &h }()); err != nil {
		t.Fatalf("valid hello rejected: %v", err)
	}
	mutations := []struct {
		name string
		fn   func(h *helloFrame)
	}{
		{name: "missing room", fn: func(h *helloFrame) { h.RoomID = "" }},
		{name: "zero expires", fn: func(h *helloFrame) { h.ExpiresAt = 0 }},
		{name: "missing you user", fn: func(h *helloFrame) { h.You.UserID = "" }},
		{name: "plaintext cap zero", fn: func(h *helloFrame) { h.MaxPlaintextBytes = 0 }},
		{name: "plaintext cap too high", fn: func(h *helloFrame) { h.MaxPlaintextBytes = MaxPlaintextBytes + 1 }},
		{name: "max members too high", fn: func(h *helloFrame) { h.MaxMembers = MaxMembers + 1 }},
		{name: "members exceed max", fn: func(h *helloFrame) {
			h.MaxMembers = 1
			h.Members = append(h.Members, helloMember{UserID: "user-c", Name: "C", Role: "member", ConnID: "conn-c"})
		}},
		{name: "duplicate user", fn: func(h *helloFrame) {
			h.Members = append(h.Members, helloMember{UserID: "user-b", Name: "B2", Role: "member", ConnID: "conn-c"})
		}},
		{name: "duplicate conn", fn: func(h *helloFrame) {
			h.Members = append(h.Members, helloMember{UserID: "user-c", Name: "C", Role: "member", ConnID: "conn-b"})
		}},
		{name: "bad member key", fn: func(h *helloFrame) {
			h.Members[0].Key = &keyAnnouncement{Sid: "bad", HPKEPub: "bad", SigPub: "bad", Sig: "bad"}
		}},
	}
	for _, tt := range mutations {
		t.Run(tt.name, func(t *testing.T) {
			h := base()
			tt.fn(&h)
			if err := validateHello(&h); !errors.Is(err, errBadFrame) {
				t.Errorf("error = %v, want errBadFrame", err)
			}
		})
	}
}

func TestDecodeMessageRejects(t *testing.T) {
	roomID := "room-1"
	alice := newTestIdentity(t)
	bob := newTestIdentity(t)
	base := func() serverMsgFrame {
		return buildServerMsg(t, roomID, "user-b", "conn-b", bob,
			[]testRecipient{{userID: "user-a", hpkePub: alice.HPKEPub}},
			0, 100, fixedMsgID(3), []byte("hi"))
	}
	if _, err := decodeMessage(func() *serverMsgFrame { f := base(); return &f }()); err != nil {
		t.Fatalf("valid message rejected: %v", err)
	}
	shortCT := encodeBase64URL(make([]byte, MinCiphertextBytes-1))
	longCT := encodeBase64URL(make([]byte, MaxCiphertextBytes+1))
	validCT := base().To[0].Ct
	mutations := []struct {
		name string
		fn   func(f *serverMsgFrame)
	}{
		{name: "missing from", fn: func(f *serverMsgFrame) { f.From = "" }},
		{name: "missing fromConnId", fn: func(f *serverMsgFrame) { f.FromConnID = "" }},
		{name: "bad msgId", fn: func(f *serverMsgFrame) { f.MsgID = "AAAA" }},
		{name: "bad sid", fn: func(f *serverMsgFrame) { f.Sid = "AAAA" }},
		{name: "negative n", fn: func(f *serverMsgFrame) { f.N = -1 }},
		{name: "n above safe", fn: func(f *serverMsgFrame) { f.N = maxSafeInteger + 1 }},
		{name: "negative ts", fn: func(f *serverMsgFrame) { f.Ts = -1 }},
		{name: "negative plaintextBytes", fn: func(f *serverMsgFrame) { f.PlaintextBytes = -1 }},
		{name: "plaintextBytes too large", fn: func(f *serverMsgFrame) { f.PlaintextBytes = MaxPlaintextBytes + 1 }},
		{name: "negative at", fn: func(f *serverMsgFrame) { f.At = -1 }},
		{name: "empty recipients", fn: func(f *serverMsgFrame) { f.To = nil }},
		{name: "self recipient", fn: func(f *serverMsgFrame) { f.To[0].UserID = "user-b" }},
		{name: "empty recipient id", fn: func(f *serverMsgFrame) { f.To[0].UserID = "" }},
		{name: "duplicate recipient", fn: func(f *serverMsgFrame) {
			f.To = []wireRecipient{f.To[0], f.To[0]}
		}},
		{name: "unsorted recipients", fn: func(f *serverMsgFrame) {
			f.To = []wireRecipient{
				{UserID: "user-z", Ct: f.To[0].Ct},
				{UserID: "user-a", Ct: f.To[0].Ct},
			}
		}},
		{name: "eight recipients", fn: func(f *serverMsgFrame) {
			f.To = nil
			for i := 0; i < MaxRecipients+1; i++ {
				f.To = append(f.To, wireRecipient{UserID: "user-" + strings.Repeat("a", i+1), Ct: validCT})
			}
		}},
		{name: "short ciphertext", fn: func(f *serverMsgFrame) { f.To[0].Ct = shortCT }},
		{name: "long ciphertext", fn: func(f *serverMsgFrame) { f.To[0].Ct = longCT }},
		{name: "bad signature length", fn: func(f *serverMsgFrame) { f.Sig = encodeBase64URL(make([]byte, 63)) }},
	}
	for _, tt := range mutations {
		t.Run(tt.name, func(t *testing.T) {
			f := base()
			tt.fn(&f)
			if _, err := decodeMessage(&f); !errors.Is(err, errBadFrame) {
				t.Errorf("error = %v, want errBadFrame", err)
			}
		})
	}
}

func TestDecodeServerFrameRejectsMsgJSON(t *testing.T) {
	alice := newTestIdentity(t)
	bob := newTestIdentity(t)
	frame := buildServerMsg(t, "room-1", "user-b", "conn-b", bob,
		[]testRecipient{{userID: "user-a", hpkePub: alice.HPKEPub}},
		0, 100, fixedMsgID(4), []byte("hi"))
	raw := marshalJSON(t, frame)
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	obj["unknown"] = true
	withUnknown, _ := json.Marshal(obj)
	if _, err := decodeServerFrame(withUnknown); !errors.Is(err, errBadFrame) {
		t.Errorf("unknown key error = %v, want errBadFrame", err)
	}
	// Non-integer n is rejected.
	obj2 := map[string]any{}
	_ = json.Unmarshal(raw, &obj2)
	obj2["n"] = 1.5
	withFloat, _ := json.Marshal(obj2)
	if _, err := decodeServerFrame(withFloat); !errors.Is(err, errBadFrame) {
		t.Errorf("fractional n error = %v, want errBadFrame", err)
	}
}
