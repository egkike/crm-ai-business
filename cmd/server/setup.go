package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/egkike/crm-ai-business/internal/application/usecase"
	"github.com/egkike/crm-ai-business/internal/auth"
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
// The subcommand has a second half. The timezone path only answers "in which zone does this
// business work?" and takes no interactive input; the Owner bootstrap of RF18 (T3) is
// createOwnerAccount below, and it shares the same ordering rule: the whole invocation is
// validated before the file is resolved, so a failure writes nothing.

// setupUsage is the Spanish usage of the bootstrap subcommand. It is printed by
// --help and never contains internals (no paths, no env names).
const setupUsage = `Uso: crm-ai-business setup --timezone=<IANA> [--business-name=<nombre>]
     crm-ai-business setup --create-owner --phone=<teléfono> --email=<email>
                           [--display-name=<nombre>] --password-stdin
     crm-ai-business setup --clear-login-attempts=<identificador>

El bootstrap del producto son dos pasos por terminal: la cuenta Owner (--create-owner) y
la zona horaria del negocio (--timezone). Todo lo demás se configura desde el panel
interno.

--create-owner crea la única cuenta Owner del producto: un segundo Owner no se puede
crear. El teléfono es la identidad con la que los canales resuelven al Owner, así que se
guarda tal cual y debe ser solo dígitos, con un '+' opcional adelante. La contraseña
entra por la entrada estándar y nunca por un argumento: un argumento queda en el
historial del shell y a la vista de cualquier proceso de la máquina.

--timezone configura el nombre IANA en el que se expresan las reservas (por ejemplo
America/Argentina/Buenos_Aires, Europe/Madrid o UTC). Es un dato del negocio, no de la
instalación: se guarda con el perfil y viaja con los datos. Un nombre que el binario no
pueda cargar se rechaza sin escribir nada.

--clear-login-attempts desbloquea la cuenta borrando el estado del gate de login.

Opciones:
  --timezone=<IANA>         zona horaria del negocio
  --business-name=<nombre>  nombre del negocio; solo se usa cuando el perfil todavía no
                            existe, porque crear la fila requiere un nombre
  --create-owner            crea la cuenta Owner; se ejecuta sola
  --phone=<teléfono>        teléfono del Owner, identidad de los canales
  --email=<email>           email del Owner, identificador del login del panel
  --display-name=<nombre>   nombre visible del Owner; opcional
  --password-stdin          lee la contraseña del Owner de la entrada estándar
  --clear-login-attempts=<identificador>
                            desbloquea la cuenta borrando el estado del gate de login
  --help                    muestra esta ayuda

No hay preguntas interactivas y la zona horaria no se toma de ninguna variable de
entorno: se configura acá una vez, y después desde el panel interno.
`

// runSetup executes the bootstrap subcommand over args (the arguments after
// "setup") and writes its confirmation to out. Every failure is returned, never
// fatal-logged here, so the caller decides the exit path and the tests can pin the
// message and the state of the file.
//
// stdin is a parameter and not os.Stdin so the Owner's password can be read from a
// pipe and pinned by a test: the credential never travels as an argument.
func runSetup(args []string, stdin io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("setup", flag.ContinueOnError)
	// The parser's own messages are English and its usage is the one this file
	// replaces below; the discarded writer keeps a raw "flag provided but not
	// defined" from ever reaching the operator.
	flags.SetOutput(io.Discard)
	timezone := flags.String("timezone", "", "zona horaria IANA del negocio")
	businessName := flags.String("business-name", "", "nombre del negocio, solo al crear el perfil")
	clearTarget := flags.String("clear-login-attempts", "", "identificador del login cuyo estado del gate se borra")
	// The flag is bound, not just registered: the Owner path is selected by the VALUE the
	// operator wrote and never by the flag's presence. `--create-owner=false` asks for
	// something else than the Owner bootstrap, and treating the bare spelling of a flag as
	// its meaning is how a `=false` creates the account it was told not to create.
	createOwner := flags.Bool("create-owner", false, "crea la cuenta Owner del producto")
	ownerPhone := flags.String("phone", "", "teléfono del Owner, identidad de los canales")
	ownerEmail := flags.String("email", "", "email del Owner, identificador del login del panel")
	ownerName := flags.String("display-name", "", "nombre visible del Owner; opcional")
	passwordStdin := flags.Bool("password-stdin", false, "lee la contraseña del Owner de la entrada estándar")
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

	// The three subcommands are exclusive, and the Owner's four flags belong to
	// --create-owner alone: a stray `--phone` on the timezone path would be silently
	// ignored, which is the kind of typo that costs an installation.
	if *createOwner {
		for _, name := range []string{"timezone", "business-name", "clear-login-attempts"} {
			if used[name] {
				return errors.New("setup: --create-owner se ejecuta solo, sin --timezone, --business-name ni --clear-login-attempts (no se escribió nada)")
			}
		}
		return createOwnerAccount(*ownerPhone, *ownerEmail, *ownerName, *passwordStdin, stdin, out)
	}
	for _, name := range []string{"phone", "email", "display-name", "password-stdin"} {
		if used[name] {
			return fmt.Errorf("setup: --%s solo tiene sentido junto con --create-owner (no se escribió nada)", name)
		}
	}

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

// createOwnerAccount is RF18's bootstrap: it reads the Owner's password from the standard
// input, validates the whole invocation before the database exists, and creates the single
// account the product mints from the terminal.
//
// The ordering is a contract, not a detail: an invalid invocation must not create a database
// file, so the validation runs before db.ResolvePath and db.Open — the same ordering
// `setup --timezone` already pins.
func createOwnerAccount(phone, email, displayName string, passwordStdin bool, stdin io.Reader, out io.Writer) error {
	// A password in argv is a password in the shell history and in the process list of the
	// machine (ps reads every argument). That is the whole reason the flag exists: this
	// subcommand has no way of accepting a credential as an argument.
	if !passwordStdin {
		return errors.New("setup: --create-owner lee la contraseña de la entrada estándar; agregá --password-stdin y escribila por stdin (una contraseña como argumento queda en el historial del shell y a la vista de cualquier proceso de la máquina). No se escribió nada")
	}

	password, err := readPassword(stdin)
	if err != nil {
		return err
	}

	input := usecase.OwnerBootstrapInput{
		Phone:       phone,
		Email:       email,
		DisplayName: displayName,
		Password:    password,
	}
	// Everything the use case would reject is rejected here, before the file is resolved: a
	// typo must not create (or migrate) a database just to be refused. The same call runs
	// again inside Create, so the rule exists once.
	if err := usecase.ValidateOwnerBootstrap(input); err != nil {
		return fmt.Errorf("setup: %w", err)
	}

	// The database is resolved exactly like the server resolves it, so the subcommand always
	// writes the file the server reads.
	path, err := db.ResolvePath(os.Getenv(db.EnvPath))
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	handle, err := db.Open(context.Background(), path)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	defer func() { _ = handle.Close() }()

	store, err := repository.NewOwnerRepo(handle)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	bootstrap, err := usecase.NewOwnerBootstrap(store)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	created, err := bootstrap.Create(context.Background(), input)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}

	// One line, and it names the login identifier only: neither the password nor its hash
	// ever reach the terminal, and the phone stays out of the operator's scrollback too.
	_, err = fmt.Fprintf(out, "crm-ai-business setup: cuenta Owner creada: %s (owner, activa)\n", created.Email)
	return err
}

// readPassword reads the Owner's password from stdin, bounded by the length the hasher
// accepts. The command only reads: it never prompts and never echoes the credential.
//
// One line, and the whole stream must be that line: a password with an embedded newline used
// to keep only its first line, so the account was created with a silent prefix of the secret
// the operator typed. A stream that carries more is refused instead of truncated — the
// credential is either what was written or nothing at all.
func readPassword(stdin io.Reader) (string, error) {
	// The limit is MaxPasswordLen+2 — the longest password the hasher accepts plus a CRLF line
	// ending — so a stream that goes past it can only be one the use case rejects anyway;
	// reading it whole would be memory spent on input nobody can use.
	reader := bufio.NewReader(io.LimitReader(stdin, auth.MaxPasswordLen+2))
	line, err := reader.ReadString('\n')
	// io.EOF is the normal end of a piped password without a trailing newline; any other
	// failure is a read error, and it is reported instead of becoming an empty credential.
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("setup: leer la contraseña de la entrada estándar: %w", err)
	}
	// Only the line ending is stripped. Trimming spaces would change the credential: "clave "
	// and "clave" are different secrets, and the operator typed the one with the space.
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return "", errors.New("setup: la entrada estándar no trae ninguna contraseña; escribila por stdin con --password-stdin y terminá con un salto de línea (no se escribió nada)")
	}
	// Prove the stream ends here. One more read must answer io.EOF: a byte means the operator
	// (or a paste) wrote another line, and keeping the first would store a prefix of the
	// secret. Reported before the database is resolved, so nothing was written.
	if _, err := reader.ReadByte(); err == nil {
		return "", errors.New("setup: la contraseña no puede tener saltos de línea: la entrada estándar trae más de una línea, y guardar sólo la primera crearía la cuenta con un prefijo de lo que se escribió (no se escribió nada)")
	} else if !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("setup: leer la contraseña de la entrada estándar: %w", err)
	}
	return password, nil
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
