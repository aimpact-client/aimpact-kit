package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// keychain keeps secrets in the login keychain of this Mac.
type keychain struct{}

const service = "aimpact-kit gmail-check"

func (keychain) Get(account string) ([]byte, error) {
	out, err := exec.Command("/usr/bin/security", "find-generic-password", "-s", service, "-a", account, "-w").Output()
	if err != nil {
		return nil, explain(err)
	}
	return bytes.TrimSuffix(out, []byte("\n")), nil
}

// Set passes the secret through standard input, as every program on the
// computer can read the arguments of another. In hex it needs no quoting.
func (k keychain) Set(account string, value []byte) error {
	if strings.ContainsAny(account, "\"\\\n") {
		return fmt.Errorf("unusual address %q", account)
	}
	command := exec.Command("/usr/bin/security", "-i")
	command.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %q -a %q -X %s\n", service, account, hex.EncodeToString(value)))
	if _, err := command.Output(); err != nil {
		return explain(err)
	}
	// Its interactive mode can fail and still end well.
	if kept, err := k.Get(account); err != nil {
		return err
	} else if !bytes.Equal(kept, value) {
		return errors.New("the keychain did not keep it")
	}
	return nil
}

func (keychain) Delete(account string) error {
	_, err := exec.Command("/usr/bin/security", "delete-generic-password", "-s", service, "-a", account).Output()
	return explain(err)
}

func explain(err error) error {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	return err
}
