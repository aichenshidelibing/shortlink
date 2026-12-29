package service

import (
	"context"
	"fmt"
	"shortlink/internal/model"
	"shortlink/internal/repository"
	"strings"
)

type DomainService struct{ repo *repository.DomainRepository }

func NewDomainService(repo *repository.DomainRepository) *DomainService {
	return &DomainService{repo: repo}
}

func validateDomainHostname(raw string) (string, error) {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\?#@") || !strings.Contains(host, ".") {
		return "", fmt.Errorf("invalid domain hostname")
	}
	return host, nil
}

func (s *DomainService) List(ctx context.Context) ([]model.Domain, error) { return s.repo.List(ctx) }
func (s *DomainService) Create(ctx context.Context, d *model.Domain) error {
	host, err := validateDomainHostname(d.Hostname)
	if err != nil {
		return err
	}
	d.Hostname = host
	if d.Purpose == "" {
		d.Purpose = "public"
	}
	d.Enabled = true
	return s.repo.Create(ctx, d)
}
func (s *DomainService) Update(ctx context.Context, id uint64, d *model.Domain) error {
	host, err := validateDomainHostname(d.Hostname)
	if err != nil {
		return err
	}
	purpose := strings.TrimSpace(d.Purpose)
	if purpose == "" {
		purpose = "public"
	}
	return s.repo.Update(ctx, id, map[string]interface{}{"hostname": host, "purpose": purpose, "is_default": d.IsDefault, "force_https": d.ForceHTTPS, "enabled": d.Enabled})
}
func (s *DomainService) Delete(ctx context.Context, id uint64) error { return s.repo.Delete(ctx, id) }
