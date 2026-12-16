package cli

import (
	"context"
	"slices"
	"testing"

	"github.com/urfave/cli/v3"
)

// --cors is * unless set, origins apart by commas or spaces, or off for none.
func TestCORSOrigins(t *testing.T) {
	parse := func(args ...string) ([]string, error) {
		var got []string
		var err error

		cmd := &cli.Command{
			Name:  "serve",
			Flags: []cli.Flag{corsFlag()},
			Action: func(_ context.Context, cmd *cli.Command) error {
				got, err = corsOrigins(cmd)

				return nil
			},
		}

		if runErr := cmd.Run(context.Background(), append([]string{"serve"}, args...)); runErr != nil {
			return nil, runErr
		}

		return got, err
	}

	for _, c := range []struct {
		args []string
		want []string
	}{
		{nil, []string{"*"}},
		{[]string{"--cors", "off"}, nil},
		{[]string{"--cors", "https://a.example.com, https://b.test"}, []string{"https://a.example.com", "https://b.test"}},
	} {
		got, err := parse(c.args...)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%v: %v, %v; want %v", c.args, got, err, c.want)
		}
	}

	if _, err := parse("--cors", "example.com"); err == nil {
		t.Error("--cors example.com: no error")
	}
}
