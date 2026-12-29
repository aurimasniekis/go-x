package webapi

import "context"

type existingReportKey struct{}

// ContextWithExistingReport returns a copy of ctx on which [ReportExisting]
// calls report. The API puts one in the context of
// [UserStore.CreateFederated]; services need it in tests of their store. A nil
// report removes the one ctx has.
func ContextWithExistingReport(ctx context.Context, report func()) context.Context {
	return context.WithValue(ctx, existingReportKey{}, report)
}

// ReportExisting tells the API that the [UserStore.CreateFederated] that ctx
// belongs to created nothing: the identity was already linked, and the user it
// returns existed. The API then records no user.signup. It does nothing when
// ctx does not ask, so a store may always call it.
//
// Calling it is optional. A store that does not is taken to have created the
// account, so two racing first sign-ins record user.signup twice unless the
// store wrote the event itself ([ChangeRecord]).
//
// Call it only when that outcome is certain: the call cannot be taken back, and
// a transaction attempt that is retried may then create the account. A SQL
// store calls it after its transaction function has returned without an error,
// not inside that function. webapitest.RunExistingReport checks a store.
func ReportExisting(ctx context.Context) {
	if report, _ := ctx.Value(existingReportKey{}).(func()); report != nil {
		report()
	}
}
