package deployments

import (
	"context"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	portainer "github.com/portainer/portainer/api"

	"github.com/compose-spec/compose-go/v2/dotenv"
)

const (
	// redactedSecretValue replaces resolved secret values in messages that leave the deployment
	redactedSecretValue = "[redacted]"
	// minRedactedLength keeps short values such as "e" or "1" from mangling every message
	minRedactedLength = 4
)

// SecretRedactor removes resolved secret values from errors and logged output, including the
// forms in which compose, dotenv and Go formatting print them.
type SecretRedactor struct {
	forms []string
}

// NewSecretRedactor returns a redactor for the values that resolving stack into resolvedStack
// added to its environment. It returns nil, which redacts nothing, when there are none.
func NewSecretRedactor(stack, resolvedStack *portainer.Stack) *SecretRedactor {
	if stack == nil || resolvedStack == nil || stack == resolvedStack {
		return nil
	}

	stored := make(map[portainer.Pair]struct{}, len(stack.Env))
	for _, pair := range stack.Env {
		stored[pair] = struct{}{}
	}

	var forms []string
	for _, pair := range resolvedStack.Env {
		if _, ok := stored[pair]; !ok {
			forms = append(forms, secretForms(pair.Value)...)
		}
	}

	return newSecretRedactor(forms)
}

// RedactResolvedSecrets redacts err with NewSecretRedactor(stack, resolvedStack).
func RedactResolvedSecrets(err error, stack, resolvedStack *portainer.Stack) error {
	return NewSecretRedactor(stack, resolvedStack).Redact(err)
}

func newSecretRedactor(forms []string) *SecretRedactor {
	forms = slices.DeleteFunc(forms, func(form string) bool { return len(form) < minRedactedLength })
	if len(forms) == 0 {
		return nil
	}

	// Replace longer forms first so a form that contains another is not partially kept
	slices.SortFunc(forms, func(a, b string) int { return len(b) - len(a) })

	return &SecretRedactor{forms: slices.Compact(forms)}
}

func (r *SecretRedactor) merge(other *SecretRedactor) *SecretRedactor {
	if r == nil {
		return other
	}

	if other == nil {
		return r
	}

	return newSecretRedactor(append(slices.Clone(r.forms), other.forms...))
}

// RedactString replaces every known form of the secret values in s.
func (r *SecretRedactor) RedactString(s string) string {
	if r == nil {
		return s
	}

	for _, form := range r.forms {
		s = strings.ReplaceAll(s, form, redactedSecretValue)
	}

	return s
}

// Redact returns err with a redacted message. The original error stays reachable through
// errors.Is and errors.As, so sentinels such as ErrDeployRejected keep working.
func (r *SecretRedactor) Redact(err error) error {
	if r == nil || err == nil {
		return err
	}

	message := err.Error()
	redacted := r.RedactString(message)
	if redacted == message {
		return err
	}

	return &redactedError{message: redacted, err: err}
}

type redactedError struct {
	message string
	err     error
}

func (e *redactedError) Error() string { return e.message }

func (e *redactedError) Unwrap() error { return e.err }

type secretRedactorContextKey struct{}

// ContextWithSecretRedactor makes the deployer redact r's secrets from the output it logs.
func ContextWithSecretRedactor(ctx context.Context, r *SecretRedactor) context.Context {
	if r == nil {
		return ctx
	}

	return context.WithValue(ctx, secretRedactorContextKey{}, secretRedactorFromContext(ctx).merge(r))
}

func secretRedactorFromContext(ctx context.Context) *SecretRedactor {
	r, _ := ctx.Value(secretRedactorContextKey{}).(*SecretRedactor)

	return r
}

// secretForms lists how a secret value can appear in a message: as stored, as dotenv parses it
// (quotes and trailing comments removed), line by line, Go-quoted (%q escapes) and, for URL or
// image references, as the host the SSRF and registry checks report.
func secretForms(value string) []string {
	values := []string{value}
	if parsed, err := dotenv.ParseWithLookup(strings.NewReader("SECRET="+value), func(string) (string, bool) { return "", false }); err == nil {
		values = append(values, parsed["SECRET"])
	}

	forms := slices.Clone(values)
	for _, v := range values {
		for line := range strings.SplitSeq(v, "\n") {
			forms = append(forms, line, strings.TrimSpace(line))
		}

		forms = append(forms, hostForms(v)...)
	}

	for _, form := range slices.Clone(forms) {
		quoted := strconv.Quote(form)
		forms = append(forms, quoted[1:len(quoted)-1])
	}

	return forms
}

// hostForms returns the host, host:port and hostname of a URL ("https://host:port/path"), an
// image reference ("host:port/team/app:tag") or an address ("host:port").
func hostForms(value string) []string {
	value = strings.TrimSpace(value)

	host := value
	if u, err := url.Parse(value); err == nil && u.Host != "" {
		host = u.Host
	} else if i := strings.Index(value, "/"); i > 0 {
		host = value[:i]
	}

	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}

	var forms []string
	if host != value && (strings.Contains(host, ".") || strings.HasPrefix(host, "localhost") || strings.Contains(host, ":")) {
		forms = append(forms, host)
	}

	// Only a numeric port marks an address; "nginx:latest" must not redact every "nginx"
	if hostname, port, err := net.SplitHostPort(host); err == nil && hostname != "" {
		if _, err := strconv.Atoi(port); err == nil {
			forms = append(forms, hostname)
		}
	}

	return forms
}
