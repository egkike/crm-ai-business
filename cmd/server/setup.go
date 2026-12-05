package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/db"
	"github.com/egkike/crm-ai-business/internal/repository"
)

// This file is the bootstrap of the business timezone (RF10, T4a): the subcommand
// `crm-ai-business setup --timezone=<IANA>`.
//
// Why a subcommand and not an environment variable: the timezone is business
// data, not deployment configuration. Every appointment of the business is a wall
// time in that zone, so the value belongs with the data (backup, restore,
// migration) and not with the container it happens to run in — an installer that
// set TZ would silently reinterpret the appointments of a business that moved, or
// that never configured anything.
//
// Why not the internal panel: the panel is F4 and does not exist yet. The canon
// ("bootstrap is a minimal CLI; everything else is configured from the internal
// panel") is satisfied by this subcommand, which stays as the installation path
// once the panel form writes the same column.
//
// Why it is not "setup --create-owner": that command will own the panel login of
// F4. This one only answers "in which zone does this business work?", it takes no
// interactive input, and a failure writes nothing.

// setupUsage is the Spanish usage of the bootstrap subcommand. It is printed by
// --help and never contains internals (no paths, no env names).
const setupUsage = `Uso: crm-ai-business setup --timezone=<IANA> [--business-name=<nombre>]
     crm-ai-business setup --clear-login-attempts=<identificador>

Configura la zona horaria del negocio: el nombre IANA en el que se expresan sus
reservas (por ejemplo America/Argentina/Buenos_Aires, Europe/Madrid o UTC). Es un
dato del negocio, no de la instalación: se guarda con el perfil y viaja con los
datos. Un nombre que el binario no pueda cargar se rechaza sin escribir nada.

Opciones:
  --timezone=<IANA>         zona horaria del negocio (obligatoria)
  --business-name=<nombre>  nombre del negocio; solo se usa cuando el perfil
                            todavía no existe, porque crear la fila requiere un
                            nombre. Sobre un perfil existente, omitirlo deja el
                            nombre como está.
  --clear-login-attempts=<identificador>
                            desbloquea la cuenta borrando el estado del gate de login.
  --help                    muestra esta ayuda

No hay preguntas interactivas y la zona horaria no se toma de ninguna variable de
entorno: se configura acá una vez, y después desde el panel interno.
`

// runSetup executes the bootstrap subcommand over args (the arguments after
// "setup") and writes its confirmation to out. Every failure is returned, never
// fatal-logged here, so the caller decides the exit path and the tests can pin the
// message and the state of the file.
func runSetup(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("setup", flag.ContinueOnError)
	// The parser's own messages are English and its usage is the one this file
	// replaces below; the discarded writer keeps a raw "flag provided but not
	// defined" from ever reaching the operator.
	flags.SetOutput(io.Discard)
	timezone := flags.String("timezone", "", "zona horaria IANA del negocio")
	businessName := flags.String("business-name", "", "nombre del negocio, solo al crear el perfil")
	clearTarget := flags.String("clear-login-attempts", "", "identificador del login cuyo estado del gate se borra")
	flags.Usage = func() { _, _ = io.WriteString(out, setupUsage) }

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			// --help is not a failure: the usage is already printed by the parser's
			// call to Usage, and the exit code stays zero.
			return nil
		}
		return errors.New("setup: argumentos inválidos; revisá el uso con --help")
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("setup: no acepta argumentos sueltos (%q)", flags.Arg(0))
	}

	// Flags USED, not values set: `--clear-login-attempts=` must reach the unlock.
	used := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { used[f.Name] = true })

	if used["clear-login-attempts"] {
		if used["timezone"] || used["business-name"] {
			return errors.New("setup: --clear-login-attempts se ejecuta solo, sin --timezone ni --business-name (no se escribió nada)")
		}
		return clearLoginAttempts(*clearTarget, out)
	}

	// The name is validated before anything touches the filesystem: a typo must not
	// create a database file (or migrate one) just to be rejected.
	iana := strings.TrimSpace(*timezone)
	if iana == "" {
		return errors.New("setup: falta --timezone=<IANA> (por ejemplo America/Argentina/Buenos_Aires); no se escribió nada")
	}
	if _, err := time.LoadLocation(iana); err != nil {
		return fmt.Errorf("setup: %q no es un nombre de zona horaria IANA (por ejemplo America/Argentina/Buenos_Aires); no se escribió nada", iana)
	}

	// The database is resolved exactly like the server resolves it, so the
	// subcommand always configures the file the server reads.
	path, err := db.ResolvePath(os.Getenv(db.EnvPath))
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	handle, err := db.Open(context.Background(), path)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	defer func() { _ = handle.Close() }()

	store, err := repository.NewBookingsRepo(handle)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	if err := store.SaveTimezone(context.Background(), iana, *businessName); err != nil {
		return fmt.Errorf("setup: %w", err)
	}

	// Read back instead of echoing the argument: the confirmation must name the
	// value the server will actually use.
	stored, err := store.LoadTimezone(context.Background())
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	if stored == "" {
		// The adapter just wrote a non-empty name, so this is a defect of the write
		// path: report it instead of printing a confirmation nobody can rely on.
		return errors.New("setup: la zona horaria no quedó guardada; revisá el archivo de la base")
	}
	_, err = fmt.Fprintf(out, "crm-ai-business setup: zona horaria del negocio guardada: %s\n", stored)
	return err
}

// clearLoginAttempts is the operator's exit from a sustained login denial: the gate never
// expires one, so the way out must not depend on the panel (which may be the blocked thing).
func clearLoginAttempts(identifier string, out io.Writer) error {
	path, err := db.ResolvePath(os.Getenv(db.EnvPath))
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	// Open the file the server would read, but never create one: a mistyped path or an
	// unset MCP_DB_PATH pointing at nothing must fail closed. Otherwise db.Open migrates a
	// fresh file and this command reports "nothing to clear" over a database the operator
	// believes is their own, silently taking them to an empty one.
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("setup: no hay ninguna base en %s; --clear-login-attempts no crea una base vacía (revisá %s)", path, db.EnvPath)
		}
		return fmt.Errorf("setup: no se pudo leer %s: %w", path, err)
	}
	handle, err := db.Open(context.Background(), path)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	defer func() { _ = handle.Close() }()
	store, err := repository.NewLoginAttemptsRepo(handle)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	admin, err := usecase.NewLockoutAdmin(store)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	cleared, err := admin.Clear(context.Background(), identifier)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	if !cleared.Found {
		_, err = fmt.Fprintf(out, "crm-ai-business setup: %s no tenía intentos de login registrados; no se borró nada\n", cleared.Identifier)
		return err
	}
	_, err = fmt.Fprintf(out, "crm-ai-business setup: desbloqueado %s; se borraron %d intentos fallidos\n", cleared.Identifier, cleared.Failures)
	return err
}
