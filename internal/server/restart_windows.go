//go:build windows

package server

import "os"

// execReplacement starts a replacement process for path and waits for it to
// exit. Windows has no exec, so the current process stays alive as a stand-in
// for the replacement. A supervisor that restarts the program when it exits,
// such as the air dev loop, then sees one running process rather than an exited
// one next to an orphaned replacement. When the replacement exits,
// execReplacement exits with its exit code, so it returns only if the
// replacement cannot be started or waited for. The replacement inherits stdin,
// stdout and stderr.
func execReplacement(path string, args, env []string) error {
	proc, err := os.StartProcess(path, args, &os.ProcAttr{
		Env:   env,
		Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
	})
	if err != nil {
		return err
	}
	state, err := proc.Wait()
	if err != nil {
		return err
	}
	osExit(state.ExitCode())
	return nil
}
