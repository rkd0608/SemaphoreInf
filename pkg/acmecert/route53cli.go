package acmecert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
)

var hostedZoneID = regexp.MustCompile(`^Z[A-Z0-9]{1,32}$`)

// Route53CLI writes the challenge record through the AWS CLI already on the relay, so the
// binary needs no Route 53 SDK. The relay's role may change only this TXT record.
type Route53CLI struct {
	AWS    string // path to the aws executable; "aws" when empty
	ZoneID string
}

func (r Route53CLI) SetTXT(ctx context.Context, name, value string) error {
	id, err := r.change(ctx, "UPSERT", name, value)
	if err != nil {
		return err
	}
	// Accept the challenge only once Route 53 serves the record.
	_, err = r.run(ctx, "route53", "wait", "resource-record-sets-changed", "--id", id)
	return err
}

func (r Route53CLI) DeleteTXT(ctx context.Context, name, value string) error {
	_, err := r.change(ctx, "DELETE", name, value)
	return err
}

func (r Route53CLI) change(ctx context.Context, action, name, value string) (string, error) {
	if !hostedZoneID.MatchString(r.ZoneID) {
		return "", errors.New("acmecert: invalid Route 53 hosted zone ID")
	}
	batch, err := json.Marshal(map[string]any{"Changes": []any{map[string]any{
		"Action": action,
		"ResourceRecordSet": map[string]any{
			"Name": name, "Type": "TXT", "TTL": 60,
			"ResourceRecords": []any{map[string]string{"Value": strconv.Quote(value)}},
		},
	}}})
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp("", "acme-change-*.json")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if _, err := file.Write(batch); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	out, err := r.run(ctx, "route53", "change-resource-record-sets", "--hosted-zone-id", r.ZoneID,
		"--change-batch", "file://"+file.Name(), "--output", "json")
	if err != nil {
		return "", err
	}
	var result struct{ ChangeInfo struct{ Id string } }
	if json.Unmarshal(out, &result) != nil || result.ChangeInfo.Id == "" {
		return "", errors.New("acmecert: Route 53 returned no change ID")
	}
	return result.ChangeInfo.Id, nil
}

func (r Route53CLI) run(ctx context.Context, args ...string) ([]byte, error) {
	aws := r.AWS
	if aws == "" {
		aws = "aws"
	}
	cmd := exec.CommandContext(ctx, aws, args...)
	cmd.Env = append(os.Environ(), "AWS_PAGER=", "AWS_CLI_AUTO_PROMPT=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("acmecert: aws %s: %w: %s", args[1], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}
