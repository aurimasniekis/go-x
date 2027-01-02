// Package workload is the simple entry point of the workload modules: a [Spec],
// which is an image and what it may do, goes in, and a running isolated
// container comes out.
//
// The main entry points are [New], [Runner.Start] and [Workload.Close]. A
// [Runner] needs an isolation.Platform that starts containers, a
// bootstrap.BinaryProvider with the helper binary, and an [Access] that the
// application writes: it registers each workload with the identity store, the
// policies and the certificate authority, and returns a [Grant]. The package
// knows no gateway, policy engine or CA type.
//
// An image name alone is the strictest form: every guarantee of
// isolation.Guarantees is demanded, TLS is to be inspected and the only thing
// the workload reaches is the gateway. With [NoNetwork] it reaches nothing at
// all, and the Access is not asked. A real engine cannot show every
// guarantee, so the operator waives those once, with a reason each, through
// [WithProfile]. A Spec may demand more than that and never less.
//
// # Start and end
//
// [Runner.Start] checks the Spec, checks the platform, asks Access for a grant,
// builds the trust files and the configuration of the helper binary, prepares
// the workload and starts it. A failure at any of those steps, also a panic or
// a context that ended, revokes the grant that Access returned and then removes
// what was made. Between preparing and starting, the Runner checks the report
// of the instance itself.
//
// [Workload.FollowLogs] writes the output of a workload as it comes.
//
// [Workload.Close] revokes the grant first and then removes the workload. The
// grant is also revoked, without removing anything, when the workload exits or
// its isolation breaks, and a failed attempt is then repeated until Close. The
// application must close every Workload.
//
// A renewal of the token that overlaps with a revocation has its context
// canceled, is waited for, and what it issued is revoked: Close returns nil
// only when nothing is left.
//
// A running workload is not told that its grant was revoked or that a policy
// changed: the gateway enforces both, and the workload sees connections fail.
//
// # Zero values and concurrency
//
// The zero Spec is not usable, as it names no image; all its other fields are
// usable as they are. The zero Runner and Workload are not usable. A Runner and
// a Workload are safe for concurrent use, provided the Platform, the
// BinaryProvider and the Access are.
package workload
