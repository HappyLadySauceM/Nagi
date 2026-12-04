package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, input io.Reader, output io.Writer) error {
	if len(args) > 0 && args[0] == "joint-synthetic" {
		return runJoint(args[1:], output)
	}
	flags := flag.NewFlagSet("nagi-shadow", flag.ContinueOnError)
	enabled := flags.Bool("enable", false, "enable one offline shadow decision")
	bot := flags.Int64("bot", 0, "selected bot account")
	group := flags.Int64("group", 0, "selected group")
	compare := flags.Bool("compare-participation", false, "compare existing policy with a captured group participation candidate")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !*enabled || *bot <= 0 || *group <= 0 || flags.NArg() != 0 {
		return errors.New("explicit -enable, -bot and -group are required")
	}
	const maxSize = 4 << 20
	data, err := io.ReadAll(io.LimitReader(input, maxSize+1))
	if err != nil || len(data) > maxSize {
		return errors.New("cannot read shadow input (limit 4 MiB)")
	}
	var item struct {
		Snapshot domain.DecisionSnapshot
		Metadata *domain.MetadataSignals
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&item); err != nil || decoder.Decode(new(any)) != io.EOF || item.Metadata == nil {
		return errors.New("expected one frozen snapshot and metadata object")
	}
	// Old frozen role labels still constrain participation. They do not identify a recipient.
	if item.Snapshot.Classification.Target == "other_agent" {
		item.Snapshot.Classification.Target = domain.TargetHuman
	}
	decision, reason, err := application.ShadowGroupDecision(*bot, *group, item.Snapshot, *item.Metadata)
	if err != nil {
		return err
	}
	if *compare {
		candidate := item.Snapshot.Classification.GroupParticipation
		if item.Snapshot.Input.GroupParticipation || candidate == nil || candidate.ShadowDecision == "" || candidate.ShadowReason == "" {
			return errors.New("expected a baseline snapshot with an evaluated group participation shadow result")
		}
		return json.NewEncoder(output).Encode(struct {
			Baseline  shadowDecision
			Candidate shadowDecision
		}{shadowDecision{decision, reason}, shadowDecision{domain.Decision(candidate.ShadowDecision), candidate.ShadowReason}})
	}
	return json.NewEncoder(output).Encode(shadowDecision{decision, reason})
}

type shadowDecision struct {
	Decision   domain.Decision
	ReasonCode string
}
