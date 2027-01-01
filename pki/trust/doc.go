// Package trust turns public CA roots into the files and environment variables
// that operating systems and language runtimes read, so that the programs in a
// container or on a build machine accept a CA of your own.
//
// It writes certificates only: input and files that hold a private key in PEM
// form are refused. It never sets a variable that turns verification off.
//
// # Entry points
//
//   - A [Bundle] is a set of roots: [New], [ParsePEM], or [FromImage] for the
//     public roots an image came with.
//   - [Prepare] runs [Adapter] values, such as [Defaults], over an [Input] and
//     merges them into a [Plan]: files, variables and overlays of the system
//     bundle.
//   - [SystemOverlays] finds the system bundles of an image.
//   - [Plan.Write] writes the files.
//   - [Handler] serves a bundle over HTTP.
//
// Nothing here mounts files or sets variables: that is the caller's work.
//
// # Zero values and concurrency
//
// The zero [Bundle] is empty; [Bundle.PKCS12] and [Prepare] refuse it. A Bundle
// is immutable and safe for concurrent use, as are the built-in adapters and
// [Handler]. A [Plan] is plain data: do not change it while another goroutine
// reads it. [Plan.Write] calls for one directory must not run at the same time
// if the directory is to end up with the files of one plan.
package trust
