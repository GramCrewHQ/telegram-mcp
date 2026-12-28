package mtproto

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/crypto"
	"github.com/gotd/td/mt"
	"github.com/gotd/td/proto"
	"github.com/gotd/td/telegram/dcs"
)

// probeTimeout bounds one connection test.
const probeTimeout = 15 * time.Second

// probeDC is the data centre a new sign-in starts at.
const probeDC = 2

// Probe tests whether Telegram answers over connections that dial opens. A
// proxy can accept every connection and still lead nowhere, so it asks the
// first question of the connection setup (req_pq_multi) and waits for the
// answer. Nothing is signed in, and no account or app ID is involved.
func Probe(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error)) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := dcs.Plain(dcs.PlainOptions{Dial: dial}).Primary(ctx, probeDC, dcs.Prod())
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })() // Recv only knows the deadline
	nonce, err := crypto.RandInt128(crypto.DefaultRand())
	if err != nil {
		return err
	}
	var b bin.Buffer
	if err := (&mt.ReqPqMultiRequest{Nonce: nonce}).Encode(&b); err != nil {
		return err
	}
	question := proto.UnencryptedMessage{MessageID: int64(proto.NewMessageID(time.Now(), proto.MessageFromClient)), MessageData: b.Copy()}
	b.Reset()
	if err := question.Encode(&b); err != nil {
		return err
	}
	if err := conn.Send(ctx, &b); err != nil {
		return err
	}
	b.Reset()
	if err := conn.Recv(ctx, &b); err != nil {
		return err
	}
	var answer proto.UnencryptedMessage
	var pq mt.ResPQ
	if answer.Decode(&b) != nil || pq.Decode(&bin.Buffer{Buf: answer.MessageData}) != nil || pq.Nonce != nonce {
		return errNotTelegram
	}
	return nil
}

// errNotTelegram: something answered, but not Telegram.
var errNotTelegram = errors.New("the answer is not from Telegram")

// ProbeResult is the outcome of Probe for the user: "" and "" if it worked,
// else a class and a plain sentence. It holds no address.
func ProbeResult(err error) (code, message string) {
	switch p := proxyProblem(err); {
	case err == nil:
		return "", ""
	case p != nil:
		return string(p.Reason), p.Error()
	}
	return ClassNetwork, "Can’t reach Telegram."
}
