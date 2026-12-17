package mcpserver

import (
	"errors"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/gem-usage-lens/core/store"
)

// The codes of this server's tool errors, beside mcptool's own
// invalid_arguments and internal_error. No tool has a required argument, so
// missing_argument never comes. usage.md's recovery table lists every one;
// usage_test.go pins that.
const (
	CodeNoData          = "no_data"            // there is no store yet
	CodeStoreOutdated   = "store_outdated"     // an older build wrote it and no ingest has opened it since
	CodeStoreUnreadable = "store_unreadable"   // it cannot be opened or read, or kept changing
	CodeConfigInvalid   = "config_invalid"     // get_budget cannot use the config file
	CodeTooLarge        = "response_too_large" // the answer is over maxResponse
)

// storeError turns what store.View reports into a tool error.
func storeError(err error) error {
	switch {
	case errors.Is(err, store.ErrNoStore):
		return mcptool.NewError(CodeNoData, "nothing has been ingested on this machine yet. The user starts gem-usage-lens-gui, or runs `gem-usage-lens ingest`.")
	case errors.Is(err, store.ErrOutdated):
		return mcptool.Errorf(CodeStoreOutdated, "%v. The user runs `gem-usage-lens ingest` once to bring it up to date.", err)
	case errors.Is(err, store.ErrUnreadable):
		return mcptool.Errorf(CodeStoreUnreadable, "%v", err).AsRetryable()
	default:
		return err
	}
}

// invalid is a refused value of the named argument.
func invalid(argument, format string, args ...any) error {
	return mcptool.Errorf(mcptool.CodeInvalidArguments, format, args...).With("argument", argument)
}
