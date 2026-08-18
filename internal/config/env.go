package config

import (
	"fmt"
	"strconv"
)

func applyEnv(cfg *Config, getenv func(string) string) error {
	if getenv == nil {
		return nil
	}
	if v := getenv("CREV_GITLAB_URL"); v != "" {
		cfg.GitLab.URL = v
	}
	if v := getenv("CREV_LLM_BASE_URL"); v != "" {
		cfg.LLM.BaseURL = v
	}
	if v := getenv("CREV_REVIEW_MIN_CONFIDENCE"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("CREV_REVIEW_MIN_CONFIDENCE: %w", err)
		}
		cfg.Review.MinConfidence = f
	}
	if v := getenv("CREV_DRY_RUN"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("CREV_DRY_RUN: %w", err)
		}
		cfg.Publish.DryRun = b
	}
	if v := getenv("CREV_STORE_PATH"); v != "" {
		cfg.Store.Path = v
	}
	return nil
}
