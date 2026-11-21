package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/acmecert"
)

// runACMECertificate issues the relay's TLS certificate from Let's Encrypt with a Route 53
// DNS-01 challenge (replaces the per-run exportable ACM certificate, which is charged per
// issuance). The certificate chain and key are written with mode 0600 into an existing
// private directory; nothing secret is printed.
func runACMECertificate(args []string) error {
	flags := flag.NewFlagSet("acme-certificate", flag.ContinueOnError)
	hostname := flags.String("hostname", "", "the relay's public hostname")
	zone := flags.String("route53-zone-id", "", "hosted zone that holds the hostname")
	certOut := flags.String("cert-out", "", "where to write the PEM certificate chain")
	keyOut := flags.String("key-out", "", "where to write the PEM private key")
	directory := flags.String("directory", acmecert.LetsEncrypt, "ACME directory URL")
	aws := flags.String("aws", "aws", "AWS CLI used for the Route 53 challenge record")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *hostname == "" || *zone == "" || *certOut == "" || *keyOut == "" || flags.NArg() != 0 {
		return errors.New("acme-certificate requires --hostname, --route53-zone-id, --cert-out and --key-out")
	}
	if *directory != acmecert.LetsEncrypt && *directory != acmecert.LetsEncryptStaging {
		return errors.New("--directory must be the Let's Encrypt production or staging directory")
	}
	for _, path := range []string{*certOut, *keyOut} {
		info, err := os.Stat(filepath.Dir(path))
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("%s must be in an existing private directory", path)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cert, key, err := acmecert.Issue(ctx, *directory, acmecert.Route53CLI{AWS: *aws, ZoneID: *zone}, *hostname)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*keyOut, key, 0o600); err != nil {
		return err
	}
	return os.WriteFile(*certOut, cert, 0o600)
}
