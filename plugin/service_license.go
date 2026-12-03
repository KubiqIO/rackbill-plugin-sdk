package plugin

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

// These fields form the customer view. Provider credentials and staff metadata
// have no representation on this interface.
type LicenseEntitlement struct {
	Active    bool    `json:"active"`
	ExpiresAt *string `json:"expires_at"`
}

type LicenseCheckHealth struct {
	State                 string  `json:"state"`
	SampledChecks         *int32  `json:"sampled_checks"`
	IPRestrictionFailures *int32  `json:"ip_restriction_failures"`
	LastIPRestrictionAt   *string `json:"last_ip_restriction_at"`
}

type LicenseDetails struct {
	ID                              *string                       `json:"id"`
	Key                             string                        `json:"key"`
	ProductID                       string                        `json:"product_id"`
	ProductName                     *string                       `json:"product_name"`
	ProductGroupID                  *string                       `json:"product_group_id"`
	Type                            string                        `json:"type"`
	Status                          string                        `json:"status"`
	EffectiveStatus                 string                        `json:"effective_status"`
	ExpiresAt                       *string                       `json:"expires_at"`
	CreatedAt                       *string                       `json:"created_at"`
	UpdatedAt                       *string                       `json:"updated_at"`
	Features                        []string                      `json:"features"`
	Releases                        []string                      `json:"releases"`
	AllowedIPs                      []string                      `json:"allowed_ips"`
	AllowedNetworks                 []string                      `json:"allowed_networks"`
	IPRestrictionsDisabled          bool                          `json:"ip_restrictions_disabled"`
	EffectiveIPRestrictionsDisabled *bool                         `json:"effective_ip_restrictions_disabled"`
	AutoAllowedIP                   bool                          `json:"auto_allowed_ip"`
	AutoAllowedIPLimit              int32                         `json:"auto_allowed_ip_limit"`
	CheckHealth                     LicenseCheckHealth            `json:"check_health"`
	Entitlements                    map[string]LicenseEntitlement `json:"entitlements"`
}

type LicenseCheck struct {
	ID         *string `json:"id"`
	CreatedAt  string  `json:"created_at"`
	IPAddress  string  `json:"ip_address"`
	ReportedIP *string `json:"reported_ip"`
	UserAgent  string  `json:"user_agent"`
	StatusCode int32   `json:"status_code"`
	Valid      *bool   `json:"valid"`
	Reason     *string `json:"reason"`
	Version    *string `json:"version"`
	Feature    *string `json:"feature"`
}

type LicenseCheckPage struct {
	Logs     []LicenseCheck `json:"logs"`
	Page     int32          `json:"page"`
	Limit    int32          `json:"limit"`
	NextPage *int32         `json:"next_page"`
}

// LicenseManager is the optional customer-facing software license capability.
// The host supplies the service's stored external reference and resolved config.
type LicenseManager interface {
	ServiceLicense(context.Context, ServiceActionInput) (LicenseDetails, error)
	ServiceLicenseChecks(ctx context.Context, service ServiceActionInput, page, limit int32) (LicenseCheckPage, error)
	ServiceLicenseUsage(ctx context.Context, service ServiceActionInput, from, to time.Time) (float64, error)
	ResetLicenseIPs(context.Context, ServiceActionInput) (ServiceActionResult, error)
}

func licenseRef(r *proto.ServiceActionRequest) ServiceActionInput {
	return ServiceActionInput{TenantID: r.GetTenantId(), ServiceID: r.GetServiceId(), ExternalRef: r.GetExternalRef(), Config: r.GetConfig()}
}

func licenseRequest(ref ServiceActionInput) *proto.ServiceActionRequest {
	return &proto.ServiceActionRequest{TenantId: ref.TenantID, ServiceId: ref.ServiceID, ExternalRef: ref.ExternalRef, Config: ref.Config}
}

func (s *provisionerGRPCServer) licenseManager() (LicenseManager, error) {
	manager, ok := s.impl.(LicenseManager)
	if !ok {
		return nil, status.Error(codes.Unimplemented, "license management unavailable")
	}
	return manager, nil
}

func (s *provisionerGRPCServer) GetServiceLicense(ctx context.Context, req *proto.ServiceActionRequest) (*proto.LicenseDetails, error) {
	manager, err := s.licenseManager()
	if err != nil {
		return nil, err
	}
	details, err := manager.ServiceLicense(ctx, licenseRef(req))
	if err != nil {
		return nil, refusedToStatus(err)
	}
	return encodeLicenseDetails(details), nil
}

func (s *provisionerGRPCServer) GetServiceLicenseChecks(ctx context.Context, req *proto.ServiceLicenseChecksRequest) (*proto.LicenseCheckPage, error) {
	manager, err := s.licenseManager()
	if err != nil {
		return nil, err
	}
	page, err := manager.ServiceLicenseChecks(ctx, licenseRef(req.Service), req.Page, req.Limit)
	if err != nil {
		return nil, refusedToStatus(err)
	}
	return encodeLicenseCheckPage(page), nil
}

func (s *provisionerGRPCServer) GetServiceLicenseUsage(ctx context.Context, req *proto.ServiceLicenseUsageRequest) (*proto.ServiceLicenseUsageResponse, error) {
	manager, err := s.licenseManager()
	if err != nil {
		return nil, err
	}
	peak, err := manager.ServiceLicenseUsage(ctx, licenseRef(req.Service), time.Unix(req.FromUnix, 0).UTC(), time.Unix(req.ToUnix, 0).UTC())
	if err != nil {
		return nil, refusedToStatus(err)
	}
	return &proto.ServiceLicenseUsageResponse{PeakClients: peak}, nil
}

func (s *provisionerGRPCServer) ResetServiceLicenseIPs(ctx context.Context, req *proto.ServiceActionRequest) (*proto.ServiceActionResponse, error) {
	manager, err := s.licenseManager()
	if err != nil {
		return nil, err
	}
	return s.action(ctx, req, manager.ResetLicenseIPs)
}

func (c *provisionerGRPCClient) ServiceLicense(ctx context.Context, ref ServiceActionInput) (LicenseDetails, error) {
	resp, err := c.client.GetServiceLicense(ctx, licenseRequest(ref))
	if err != nil {
		return LicenseDetails{}, refusedFromStatus(err)
	}
	return decodeLicenseDetails(resp), nil
}

func (c *provisionerGRPCClient) ServiceLicenseChecks(ctx context.Context, ref ServiceActionInput, page, limit int32) (LicenseCheckPage, error) {
	resp, err := c.client.GetServiceLicenseChecks(ctx, &proto.ServiceLicenseChecksRequest{Service: licenseRequest(ref), Page: page, Limit: limit})
	if err != nil {
		return LicenseCheckPage{}, refusedFromStatus(err)
	}
	return decodeLicenseCheckPage(resp), nil
}

func (c *provisionerGRPCClient) ServiceLicenseUsage(ctx context.Context, ref ServiceActionInput, from, to time.Time) (float64, error) {
	resp, err := c.client.GetServiceLicenseUsage(ctx, &proto.ServiceLicenseUsageRequest{Service: licenseRequest(ref), FromUnix: from.Unix(), ToUnix: to.Unix()})
	if err != nil {
		return 0, refusedFromStatus(err)
	}
	return resp.PeakClients, nil
}

func (c *provisionerGRPCClient) ResetLicenseIPs(ctx context.Context, ref ServiceActionInput) (ServiceActionResult, error) {
	return c.action(ctx, ref, c.client.ResetServiceLicenseIPs)
}

func encodeLicenseEntitlement(in LicenseEntitlement) *proto.LicenseEntitlement {
	out := &proto.LicenseEntitlement{
		Active:    in.Active,
		ExpiresAt: in.ExpiresAt,
	}
	return out
}

func decodeLicenseEntitlement(in *proto.LicenseEntitlement) LicenseEntitlement {
	if in == nil {
		return LicenseEntitlement{}
	}
	out := LicenseEntitlement{
		Active:    in.Active,
		ExpiresAt: in.ExpiresAt,
	}
	return out
}

func encodeLicenseCheckHealth(in LicenseCheckHealth) *proto.LicenseCheckHealth {
	out := &proto.LicenseCheckHealth{
		State:                 in.State,
		SampledChecks:         in.SampledChecks,
		IpRestrictionFailures: in.IPRestrictionFailures,
		LastIpRestrictionAt:   in.LastIPRestrictionAt,
	}
	return out
}

func decodeLicenseCheckHealth(in *proto.LicenseCheckHealth) LicenseCheckHealth {
	if in == nil {
		return LicenseCheckHealth{}
	}
	out := LicenseCheckHealth{
		State:                 in.State,
		SampledChecks:         in.SampledChecks,
		IPRestrictionFailures: in.IpRestrictionFailures,
		LastIPRestrictionAt:   in.LastIpRestrictionAt,
	}
	return out
}

func encodeLicenseDetails(in LicenseDetails) *proto.LicenseDetails {
	out := &proto.LicenseDetails{
		Id:                              in.ID,
		Key:                             in.Key,
		ProductId:                       in.ProductID,
		ProductName:                     in.ProductName,
		ProductGroupId:                  in.ProductGroupID,
		Type:                            in.Type,
		Status:                          in.Status,
		EffectiveStatus:                 in.EffectiveStatus,
		ExpiresAt:                       in.ExpiresAt,
		CreatedAt:                       in.CreatedAt,
		UpdatedAt:                       in.UpdatedAt,
		Features:                        in.Features,
		Releases:                        in.Releases,
		AllowedIps:                      in.AllowedIPs,
		AllowedNetworks:                 in.AllowedNetworks,
		IpRestrictionsDisabled:          in.IPRestrictionsDisabled,
		EffectiveIpRestrictionsDisabled: in.EffectiveIPRestrictionsDisabled,
		AutoAllowedIp:                   in.AutoAllowedIP,
		AutoAllowedIpLimit:              in.AutoAllowedIPLimit,
		CheckHealth:                     encodeLicenseCheckHealth(in.CheckHealth),
		Entitlements:                    make(map[string]*proto.LicenseEntitlement, len(in.Entitlements)),
	}
	for code, coverage := range in.Entitlements {
		out.Entitlements[code] = encodeLicenseEntitlement(coverage)
	}
	return out
}

func decodeLicenseDetails(in *proto.LicenseDetails) LicenseDetails {
	if in == nil {
		return LicenseDetails{}
	}
	out := LicenseDetails{
		ID:                              in.Id,
		Key:                             in.Key,
		ProductID:                       in.ProductId,
		ProductName:                     in.ProductName,
		ProductGroupID:                  in.ProductGroupId,
		Type:                            in.Type,
		Status:                          in.Status,
		EffectiveStatus:                 in.EffectiveStatus,
		ExpiresAt:                       in.ExpiresAt,
		CreatedAt:                       in.CreatedAt,
		UpdatedAt:                       in.UpdatedAt,
		Features:                        in.Features,
		Releases:                        in.Releases,
		AllowedIPs:                      in.AllowedIps,
		AllowedNetworks:                 in.AllowedNetworks,
		IPRestrictionsDisabled:          in.IpRestrictionsDisabled,
		EffectiveIPRestrictionsDisabled: in.EffectiveIpRestrictionsDisabled,
		AutoAllowedIP:                   in.AutoAllowedIp,
		AutoAllowedIPLimit:              in.AutoAllowedIpLimit,
		CheckHealth:                     decodeLicenseCheckHealth(in.CheckHealth),
		Entitlements:                    make(map[string]LicenseEntitlement, len(in.Entitlements)),
	}
	for code, coverage := range in.Entitlements {
		out.Entitlements[code] = decodeLicenseEntitlement(coverage)
	}
	return out
}

func encodeLicenseCheck(in LicenseCheck) *proto.LicenseCheck {
	out := &proto.LicenseCheck{
		Id:         in.ID,
		CreatedAt:  in.CreatedAt,
		IpAddress:  in.IPAddress,
		ReportedIp: in.ReportedIP,
		UserAgent:  in.UserAgent,
		StatusCode: in.StatusCode,
		Valid:      in.Valid,
		Reason:     in.Reason,
		Version:    in.Version,
		Feature:    in.Feature,
	}
	return out
}

func decodeLicenseCheck(in *proto.LicenseCheck) LicenseCheck {
	if in == nil {
		return LicenseCheck{}
	}
	out := LicenseCheck{
		ID:         in.Id,
		CreatedAt:  in.CreatedAt,
		IPAddress:  in.IpAddress,
		ReportedIP: in.ReportedIp,
		UserAgent:  in.UserAgent,
		StatusCode: in.StatusCode,
		Valid:      in.Valid,
		Reason:     in.Reason,
		Version:    in.Version,
		Feature:    in.Feature,
	}
	return out
}

func encodeLicenseCheckPage(in LicenseCheckPage) *proto.LicenseCheckPage {
	out := &proto.LicenseCheckPage{
		Logs:     make([]*proto.LicenseCheck, len(in.Logs)),
		Page:     in.Page,
		Limit:    in.Limit,
		NextPage: in.NextPage,
	}
	for i, check := range in.Logs {
		out.Logs[i] = encodeLicenseCheck(check)
	}
	return out
}

func decodeLicenseCheckPage(in *proto.LicenseCheckPage) LicenseCheckPage {
	if in == nil {
		return LicenseCheckPage{}
	}
	out := LicenseCheckPage{
		Logs:     make([]LicenseCheck, len(in.Logs)),
		Page:     in.Page,
		Limit:    in.Limit,
		NextPage: in.NextPage,
	}
	for i, check := range in.Logs {
		out.Logs[i] = decodeLicenseCheck(check)
	}
	return out
}
