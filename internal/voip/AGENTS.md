# lalmax-nvr — VoIP

## Signaling and media lifetime

- [Transactions](transaction.go) handle repeated requests and ACKs. Check dialog tags, Call-ID and CSeq before applying an in-dialog change. Repeated INVITEs must not allocate another publisher. Exercise [lost answers and retransmission](transaction_test.go).
- [Manual answer](server.go) requires a ringing dialog with the original INVITE and no publisher. Cover rejection, ring timeout and a late CANCEL after a final response.
- [Renegotiation](renegotiation.go) prepares the replacement before releasing the existing session. On replacement failure dispose the candidate and preserve working media. A successful re-INVITE waits for its ACK. UPDATE can refresh the target without SDP.

## Browser ownership

[Inbound talk](inbound_talk.go) permits one attached or attaching browser.
After asynchronous setup, recheck the dialog, publisher, generation and token
expiry. A successful media replacement resets the old attachment. Keep
browser detach separate from SIP hangup.

In [outbound calls](outbound.go), check cancellation racing a final response,
lease expiry and cleanup. A repeated successful INVITE response still needs
an ACK. Verify one [history record](history.go) for each finished call.

Use the [VoIP workflow](../../.agents/skills/lalmax-nvr-voip/SKILL.md)
for settings rollback, call controls and browser tests.
