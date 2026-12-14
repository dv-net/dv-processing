package repos

import "github.com/jackc/pgx/v5"

type Option func(*Options)

type Options struct {
	Tx pgx.Tx
}

func parseOptions(opts ...Option) Options {
	options := Options{}
	for _, opt := range opts {
		opt(&options)
	}

	return options
}

func WithTx(tx pgx.Tx) Option {
	return func(o *Options) {
		o.Tx = tx
	}
}

// TxFrom returns the transaction passed in opts, or nil.
func TxFrom(opts ...Option) pgx.Tx {
	return parseOptions(opts...).Tx
}
