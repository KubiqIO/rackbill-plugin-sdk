package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

const (
	LicenseAllowlistIPs      = "allowed_ips"
	LicenseAllowlistNetworks = "allowed_networks"
)

// LicenseAllowlistEdit addresses one entry on one list. Previous is the exact
// stored value. Omit it to add an entry, or omit Value to remove an entry.
type LicenseAllowlistEdit struct {
	List     string  `json:"list"`
	Previous *string `json:"previous,omitempty"`
	Value    *string `json:"value,omitempty"`
}

// Validate checks a new address or CIDR without preventing removal of legacy entries.
func (edit LicenseAllowlistEdit) Validate() error {
	if edit.List != LicenseAllowlistIPs && edit.List != LicenseAllowlistNetworks {
		return errors.New("Choose the IP or network allowlist.")
	}
	if edit.Value == nil {
		if edit.Previous == nil {
			return errors.New("Supply an entry to add, edit or remove.")
		}
		return nil
	}
	value := strings.TrimSpace(*edit.Value)
	if edit.List == LicenseAllowlistIPs {
		if ip, err := netip.ParseAddr(value); err != nil || ip.Zone() != "" {
			return errors.New("Enter an IPv4 or IPv6 address.")
		}
		return nil
	}
	prefix, err := netip.ParsePrefix(value)
	if err != nil {
		return errors.New("Enter an IPv4 or IPv6 network in CIDR notation.")
	}
	if prefix != prefix.Masked() {
		return fmt.Errorf("Use the network address %s for this prefix.", prefix.Masked())
	}
	return nil
}

// LicenseAllowlistEditor is the optional staff-only extension to LicenseManager.
type LicenseAllowlistEditor interface {
	EditLicenseAllowlist(context.Context, ServiceActionInput, LicenseAllowlistEdit) (ServiceActionResult, error)
}

func (s *provisionerGRPCServer) EditServiceLicenseAllowlist(ctx context.Context, req *proto.ServiceLicenseAllowlistRequest) (*proto.ServiceActionResponse, error) {
	editor, ok := s.impl.(LicenseAllowlistEditor)
	if !ok {
		return nil, status.Error(codes.Unimplemented, "license allowlist editing unavailable")
	}
	result, err := editor.EditLicenseAllowlist(ctx, licenseRef(req.Service), LicenseAllowlistEdit{List: req.List, Previous: req.Previous, Value: req.Value})
	if err != nil {
		return nil, refusedToStatus(err)
	}
	return &proto.ServiceActionResponse{Status: result.Status, FailureReason: result.FailureReason}, nil
}

func (c *provisionerGRPCClient) EditLicenseAllowlist(ctx context.Context, ref ServiceActionInput, edit LicenseAllowlistEdit) (ServiceActionResult, error) {
	resp, err := c.client.EditServiceLicenseAllowlist(ctx, &proto.ServiceLicenseAllowlistRequest{
		Service: licenseRequest(ref), List: edit.List, Previous: edit.Previous, Value: edit.Value,
	})
	if err != nil {
		return ServiceActionResult{}, refusedFromStatus(err)
	}
	return ServiceActionResult{Status: resp.Status, FailureReason: resp.FailureReason}, nil
}
