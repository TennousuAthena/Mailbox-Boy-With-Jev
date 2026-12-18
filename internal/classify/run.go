package classify

import (
	"context"

	"mailbox-labeler/internal/mail"
	"mailbox-labeler/internal/policy"
	"mailbox-labeler/internal/taxonomy"
	"mailbox-labeler/internal/typesafe"
)

type Evaluator interface {
	SystemOne(ctx context.Context, req typesafe.Request) (*typesafe.Response, error)
}

func Run(ctx context.Context, doc taxonomy.Document, email mail.Email, ev Evaluator) (typesafe.Request, *typesafe.Response, policy.Decision, error) {
	req, err := BuildRequest(doc, email)
	if err != nil {
		return typesafe.Request{}, nil, policy.Decision{}, err
	}
	resp, err := ev.SystemOne(ctx, req)
	if err != nil {
		return req, nil, policy.Decision{}, err
	}
	dec := policy.Decide(doc, email, resp)
	return req, resp, dec, nil
}
