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
	compare := flags.Bool("compare-participation", false, "inspect a historical group participation shadow result")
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
		Observed *shadowDecision
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&item); err != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("expected one frozen snapshot object")
	}
	if *compare {
		task := item.Snapshot.Input.Task
		if task.Kind != "group" || task.BotID != *bot || task.TargetID != *group {
			return errors.New("snapshot outside selected group")
		}
		candidate := item.Snapshot.Classification.GroupParticipation
		if item.Snapshot.Input.GroupParticipation || candidate == nil || item.Observed == nil ||
			!validHistoricalAction(*item.Observed) || !validHistoricalAction(shadowDecision{domain.Decision(candidate.ShadowDecision), candidate.ShadowReason}) {
			return errors.New("expected a historical shadow snapshot and its recorded Observed action")
		}
		return json.NewEncoder(output).Encode(struct {
			Baseline  shadowDecision
			Candidate shadowDecision
		}{*item.Observed, shadowDecision{domain.Decision(candidate.ShadowDecision), candidate.ShadowReason}})
	}
	if !item.Snapshot.Input.GroupParticipation {
		return errors.New("historical snapshot lacks current group participation classification")
	}
	if freeze := item.Snapshot.Input.GroupParticipationFreeze; freeze != nil && freeze.Version < domain.GroupParticipationFreezeVersion {
		return errors.New("snapshot uses a retired intent policy")
	}
	if item.Metadata == nil {
		return errors.New("expected metadata saved with the original decision")
	}
	decision, reason, err := application.ShadowGroupDecision(*bot, *group, item.Snapshot, *item.Metadata)
	if err != nil {
		return err
	}
	if decision != domain.DecisionReply && decision != domain.DecisionSilent {
		return errors.New("frozen snapshot does not produce a current decision")
	}
	return json.NewEncoder(output).Encode(shadowDecision{decision, reason})
}

type shadowDecision struct {
	Decision   domain.Decision
	ReasonCode string
}

func validHistoricalAction(action shadowDecision) bool {
	return action.ReasonCode != "" && (action.Decision == domain.DecisionReply ||
		action.Decision == domain.DecisionSilent || action.Decision == domain.DecisionDefer)
}
