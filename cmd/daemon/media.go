// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/config"
	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/media"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// mediaKeys are the flags of work item attachments.
var mediaKeys = []string{
	"media-dir", "media-signing-secret-file", "media-url-ttl", "media-max-upload-bytes",
	"media-s3-endpoint", "media-s3-bucket", "media-s3-prefix", "media-s3-region", "media-s3-ca-cert", "media-s3-credentials-file",
}

func addMediaFlags(flags *pflag.FlagSet) {
	flags.String("media-dir", "", "Directory for work item attachments when no --media-s3-endpoint is set (default: <state-dir>/media)")
	flags.String("media-signing-secret-file", "", "Path to the secret that signs /media playback URLs (or set FLOW_MEDIA_SIGNING_SECRET; default: <state-dir>/media-signing.key, created on first start)")
	flags.Duration("media-url-ttl", media.DefaultURLTTL, "How long signed /media playback URLs stay valid")
	flags.Int64("media-max-upload-bytes", workflow.DefaultMaxAttachmentBytes, "Size limit of one work item attachment")
	flags.String("media-s3-endpoint", "", "S3-compatible endpoint URL for work item attachments (path-style; empty keeps them in --media-dir)")
	flags.String("media-s3-bucket", "", "S3 bucket for work item attachments")
	flags.String("media-s3-prefix", "flow-media/", "Object key prefix inside the media S3 bucket")
	flags.String("media-s3-region", "us-east-1", "S3 signing region of the media bucket")
	flags.String("media-s3-ca-cert", "", "Path to PEM CA bundle for the media S3 endpoint")
	flags.String("media-s3-credentials-file", "", "Path to YAML/JSON file with the media bucket's access_key and secret_key (or set FLOW_MEDIA_S3_ACCESS_KEY and FLOW_MEDIA_S3_SECRET_KEY)")
}

// injectMedia configures work item attachments: the local media directory or
// an S3 bucket, and the signing secret of /media URLs (never logged).
func injectMedia(cfg *flowDaemon.ServerConfig) error {
	secret := strings.TrimSpace(viper.GetString("media-signing-secret"))
	if f := strings.TrimSpace(viper.GetString("media-signing-secret-file")); f != "" || secret == "" {
		if f == "" {
			f = filepath.Join(config.GlobalPaths.StateDir, "media-signing.key")
		}
		b, err := media.LoadOrCreateSecret(f)
		if err != nil {
			return err
		}
		secret = string(b)
	}
	signer, err := media.NewSigner([]byte(secret))
	if err != nil {
		return err
	}
	var store media.Store
	if endpoint := strings.TrimSpace(viper.GetString("media-s3-endpoint")); endpoint != "" {
		accessKey := strings.TrimSpace(viper.GetString("media-s3-access-key"))
		secretKey := strings.TrimSpace(viper.GetString("media-s3-secret-key"))
		if credsFile := strings.TrimSpace(viper.GetString("media-s3-credentials-file")); credsFile != "" {
			creds, err := audit.LoadS3CredentialsFile(credsFile)
			if err != nil {
				return err
			}
			accessKey, secretKey = creds.AccessKey, creds.SecretKey
		}
		s3, err := media.NewS3Store(media.S3Config{
			Endpoint: endpoint, Bucket: viper.GetString("media-s3-bucket"), Prefix: viper.GetString("media-s3-prefix"),
			Region: viper.GetString("media-s3-region"), AccessKey: accessKey, SecretKey: secretKey,
			CACertPath: strings.TrimSpace(viper.GetString("media-s3-ca-cert")),
		})
		if err != nil {
			return fmt.Errorf("init media store: %w", err)
		}
		store = s3
		log.Info("work item media in s3", "bucket", viper.GetString("media-s3-bucket"))
	} else {
		dir := strings.TrimSpace(viper.GetString("media-dir"))
		if dir == "" {
			dir = filepath.Join(config.GlobalPaths.StateDir, "media")
		}
		fs, err := media.NewFSStore(dir)
		if err != nil {
			return fmt.Errorf("init media store: %w", err)
		}
		store = fs
		log.Info("work item media on disk", "dir", dir)
	}
	cfg.Media = workflow.MediaConfig{
		Store: store, Signer: signer,
		MaxUploadBytes: viper.GetInt64("media-max-upload-bytes"),
		URLTTL:         viper.GetDuration("media-url-ttl"),
	}
	return nil
}
