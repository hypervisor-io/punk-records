package hookcli

import "encoding/json"

// Antigravity inbox adapter (M7). Contract: Antigravity hooks.md:
//
//   - PreInvocation output {"injectSteps": [{"systemMessage":
//     {"systemMessage": <text>}}]} injects a system message before the
//     model call. PreInvocation fires before EVERY model invocation
//     (invocationNum is 0-indexed per call), so unlike the capture
//     path's invocationNum==0 gate (translateAntigravity, normalize.go)
//     the inbox injects on every invocation while unread messages
//     exist - the messages disappear once acked, so a quiet inbox
//     carries only the routing identity block. injectSteps is Optional;
//     silence is valid on every other event.
//   - Stop output decision is REQUIRED: "continue" prevents the stop
//     and re-enters the execution loop, any other value allows it.
//     reason is the ONLY message carrier: "if decision is continue, this
//     message is injected as a system message" - a bare
//     {"decision":"continue"} would re-enter the loop with no content, so
//     the continuation reply is always
//     {"decision":"continue","reason":<rendered>}. The fail-open and
//     not-delivered answer is {"decision":"allow"}, printed on every
//     Stop invocation exactly like printAntigravityStopReply does for
//     the capture path (hookcli.go).
//   - Antigravity Stop payloads carry continuationActive (true while the
//     agent is doing work that a Stop hook asked for in this turn). When
//     continuationActive is true, Stop refuses to continue (returns
//     {"decision":"allow"}) and antigravityInboxCanCarry prevents
//     leasing messages it will not deliver.
//   - --event wins when supplied; otherwise parseAntigravityInboxPayload
//     reads hookEventName from the native payload.

func init() {
	RegisterInboxClient(InboxClient{
		Name:           "antigravity",
		AllowContinue:  true,
		CanCarry:       antigravityInboxCanCarry,
		GuidanceEvents: []string{"PreInvocation"},
		Reply:          replyAntigravityInbox,
	})
}

// antigravityInboxCanCarry: PreInvocation carries injectSteps on every
// fire; Stop carries content only inside a continuation's reason, and
// only when continuationActive is false. A Stop whose continuation was
// refused (cap or continuationActive) must not lease messages it would
// then have to leave undelivered - they wait for the next PreInvocation
// instead.
func antigravityInboxCanCarry(p InboxPayload, cont bool) bool {
	switch p.Event {
	case "PreInvocation":
		return true
	case "Stop":
		return cont && !p.ContinuationActive
	}
	return false
}

// replyAntigravityInbox writes Antigravity's reply. PreInvocation carries
// the routing guidance (Delivery.Guidance) ahead of any rendered
// envelope; on an empty inbox the guidance alone is a valid injectSteps
// object (Antigravity has no wake transport, so no wake wording). Stop
// requires a decision on every path, and reason is the only message
// carrier.
func replyAntigravityInbox(req InboxReplyRequest) InboxReply {
	d := req.Delivery
	switch req.Payload.Event {
	case "Stop":
		// decision is Required on Stop on every path - delivered or
		// not, fail-open included (mirrors printAntigravityStopReply's
		// "never leave a blocking hook hanging" discipline).
		if d.Rendered != "" && d.Continue && !req.Payload.ContinuationActive {
			return InboxReply{Out: antigravityJSONLine(map[string]any{
				"decision": "continue", "reason": d.Rendered}), Delivered: true}
		}
		return InboxReply{Out: antigravityJSONLine(map[string]any{"decision": "allow"})}
	case "PreInvocation":
		text := d.Guidance + d.Rendered
		if text == "" {
			return InboxReply{}
		}
		return InboxReply{Out: antigravityJSONLine(map[string]any{
			"injectSteps": []map[string]any{
				{"systemMessage": map[string]string{"systemMessage": text}},
			},
		}), Delivered: d.Rendered != ""}
	}
	return InboxReply{}
}

func antigravityJSONLine(v map[string]any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return append(b, '\n')
}
