// SPDX-License-Identifier: GPL-2.0-only
package daemon

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/domain"
)

func initAuditSink(base domain.Store) (domain.Store, audit.Sink, error) {
	sinkFile := strings.TrimSpace(viper.GetString("audit-sink-file"))
	s3Endpoint := strings.TrimSpace(viper.GetString("audit-s3-endpoint"))
	s3Bucket := strings.TrimSpace(viper.GetString("audit-s3-bucket"))

	if sinkFile == "" && s3Endpoint == "" && s3Bucket == "" {
		return base, nil, nil
	}

	startSeq := uint64(0)
	prevHash := audit.GenesisHash
	var targets []audit.Target

	cleanupOnErr := func() {
		for _, t := range targets {
			_ = t.Close()
		}
	}

	if sinkFile != "" {
		ft, seq, head, err := audit.OpenFileTarget(sinkFile)
		if err != nil {
			cleanupOnErr()
			return nil, nil, err
		}
		startSeq = seq
		prevHash = head
		targets = append(targets, ft)
		log.Info("audit file sink enabled", "path", sinkFile, "resume_seq", startSeq)
	}

	if s3Endpoint != "" || s3Bucket != "" {
		accessKey := strings.TrimSpace(viper.GetString("audit-s3-access-key"))
		secretKey := strings.TrimSpace(viper.GetString("audit-s3-secret-key"))
		if credsFile := strings.TrimSpace(viper.GetString("audit-s3-credentials-file")); credsFile != "" {
			creds, err := audit.LoadS3CredentialsFile(credsFile)
			if err != nil {
				cleanupOnErr()
				return nil, nil, err
			}
			accessKey = creds.AccessKey
			secretKey = creds.SecretKey
		}
		s3t, err := audit.NewS3ObjectLockTarget(audit.S3Config{
			Endpoint:   s3Endpoint,
			Bucket:     s3Bucket,
			Prefix:     viper.GetString("audit-s3-prefix"),
			Region:     viper.GetString("audit-s3-region"),
			AccessKey:  accessKey,
			SecretKey:  secretKey,
			LockMode:   viper.GetString("audit-s3-lock-mode"),
			RetainDays: viper.GetInt("audit-s3-retain-days"),
			CACertPath: strings.TrimSpace(viper.GetString("audit-s3-ca-cert")),
		})
		if err != nil {
			cleanupOnErr()
			return nil, nil, fmt.Errorf("s3 object lock target: %w", err)
		}
		targets = append(targets, s3t)
		log.Info("audit s3 object-lock sink enabled", "endpoint", s3Endpoint, "bucket", s3Bucket)
	}

	sink := audit.NewChainSink(startSeq, prevHash, targets...)
	return audit.WrapStore(base, sink), sink, nil
}
