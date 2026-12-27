package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jclement/dlish/internal/api"
	"github.com/jclement/dlish/internal/store"
)

// ResetPassword lets the owner of the server back in. It reads the new password as one line from in;
// an empty line makes one up and prints it. dlish may keep running meanwhile. Whoever can run this
// can read the database anyway, so it asks for no proof.
func ResetPassword(ctx context.Context, cfg Config, in io.Reader, out io.Writer) error {
	if _, err := os.Stat(cfg.database()); err != nil {
		return fmt.Errorf("there is no dlish database at %s. Check DLISH_CONFIG_DIR", cfg.database())
	}
	db, err := store.Open(ctx, cfg.database(), cfg.MediaDir)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	name, err := db.Username(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("there is no account yet. Open dlish in a browser to create it")
	}
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "New password for %s (leave empty to have one made): ", name)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("reading the password: %w", err)
	}
	password := strings.TrimRight(line, "\r\n")
	made := password == ""
	if made {
		password = rand.Text()
	}
	if problem := api.PasswordProblem(password); problem != "" {
		return errors.New(problem)
	}
	if err := db.SetPassword(ctx, password); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(out, "\nThe password is changed, and everyone is signed out.")
	if made {
		_, _ = fmt.Fprintln(out, "The new password is:", password)
	}
	return nil
}
