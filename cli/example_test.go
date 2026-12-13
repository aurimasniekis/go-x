package cli_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/aurimasniekis/go-x/buildinfo"
	"github.com/aurimasniekis/go-x/cli"
)

// Execute runs a program body and maps its error to an exit code. In a
// real program call [cli.Main] instead, which also handles signals.
func ExampleExecute() {
	run := func(_ context.Context, args []string, stdout, _ io.Writer) error {
		if len(args) == 0 {
			return fmt.Errorf("%w: a name is required", cli.ErrUsage)
		}
		_, err := fmt.Fprintf(stdout, "hello %s\n", args[0])
		return err
	}
	code := cli.Execute(context.Background(), run, []string{"gopher"}, os.Stdout, os.Stderr)
	fmt.Println("exit", code)
	code = cli.Execute(context.Background(), run, nil, os.Stdout, os.Stdout, cli.WithName("hello"))
	fmt.Println("exit", code)
	// Output:
	// hello gopher
	// exit 0
	// hello: usage error: a name is required
	// exit 2
}

// Dispatch routes the first argument to a command; VersionCommand and
// HealthcheckCommand are ready-made commands.
func ExampleDispatch() {
	info := buildinfo.Info{Name: "app", Version: "1.4.0"}
	run := cli.Dispatch(
		cli.Command{Name: "serve", Summary: "run the server", Run: func(_ context.Context, _ []string, stdout, _ io.Writer) error {
			_, err := fmt.Fprintln(stdout, "serving")
			return err
		}},
		cli.VersionCommand(info),
		cli.HealthcheckCommand("http://127.0.0.1:8080/readyz"),
	)
	code := cli.Execute(context.Background(), run, []string{"serve"}, os.Stdout, os.Stderr)
	fmt.Println("exit", code)
	// Output:
	// serving
	// exit 0
}

func ExampleExitCode() {
	fmt.Println(cli.ExitCode(nil))
	fmt.Println(cli.ExitCode(errors.New("boom")))
	fmt.Println(cli.ExitCode(fmt.Errorf("%w: bad flag", cli.ErrUsage)))
	fmt.Println(cli.ExitCode(&cli.ExitError{Code: 3}))
	// Output:
	// 0
	// 1
	// 2
	// 3
}

func ExampleVersionCommand() {
	cmd := cli.VersionCommand(buildinfo.Info{Name: "app", Version: "1.4.0"})
	_ = cmd.Run(context.Background(), []string{"-json"}, os.Stdout, os.Stderr)
	// Output: {"name":"app","version":"1.4.0","go_version":"","platform":""}
}
