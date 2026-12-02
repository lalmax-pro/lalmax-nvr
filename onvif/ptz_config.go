package onvif

import (
	"context"
	"encoding/xml"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// PTZ Node and Configuration queries.

// PTZNode represents a PTZ node.
type PTZNode struct {
	Token               string `json:"token"`
	Name                string `json:"name"`
	FixedHomePosition   bool   `json:"fixed_home_position"`
	GeoMove             bool   `json:"geo_move"`
	MaximumNumberOfPresets int `json:"max_presets"`
	HomeSupported       bool   `json:"home_supported"`
}

// PTZConfiguration represents a PTZ configuration.
type PTZConfiguration struct {
	Token               string `json:"token"`
	Name                string `json:"name"`
	UseCount            int    `json:"use_count"`
	NodeToken           string `json:"node_token"`
	DefaultAbsolutePantTiltPositionSpace string `json:"default_absolute_pantilt_space,omitempty"`
	DefaultAbsoluteZoomPositionSpace     string `json:"default_absolute_zoom_space,omitempty"`
	DefaultRelativePanTiltTranslationSpace string `json:"default_relative_pantilt_space,omitempty"`
	DefaultRelativeZoomTranslationSpace   string `json:"default_relative_zoom_space,omitempty"`
	DefaultContinuousPanTiltVelocitySpace string `json:"default_continuous_pantilt_space,omitempty"`
	DefaultContinuousZoomVelocitySpace   string `json:"default_continuous_zoom_space,omitempty"`
	DefaultPTZSpeed     *PTZSpeed `json:"default_ptz_speed,omitempty"`
	DefaultPTZTimeout   string    `json:"default_ptz_timeout,omitempty"`
}

// PTZSpeed represents PTZ speed.
type PTZSpeed struct {
	PanTilt Vector2D `json:"pan_tilt"`
	Zoom    Vector1D `json:"zoom"`
}

// PTZConfigurationOptions represents PTZ configuration options.
type PTZConfigurationOptions struct {
	Spaces     PTZSpaces `json:"spaces"`
	PTZTimeout Range     `json:"ptz_timeout"` // Bounds in seconds.
}

// PTZSpaces represents PTZ spaces.
type PTZSpaces struct {
	AbsolutePanTiltPositionSpace    []PTZSpace `json:"absolute_pantilt_space,omitempty"`
	AbsoluteZoomPositionSpace       []PTZSpace `json:"absolute_zoom_space,omitempty"`
	RelativePanTiltTranslationSpace []PTZSpace `json:"relative_pantilt_space,omitempty"`
	RelativeZoomTranslationSpace    []PTZSpace `json:"relative_zoom_space,omitempty"`
	ContinuousPanTiltVelocitySpace  []PTZSpace `json:"continuous_pantilt_space,omitempty"`
	ContinuousZoomVelocitySpace     []PTZSpace `json:"continuous_zoom_space,omitempty"`
	PanTiltSpeedSpace               []PTZSpace `json:"pantilt_speed_space,omitempty"`
	ZoomSpeedSpace                  []PTZSpace `json:"zoom_speed_space,omitempty"`
}

// PTZSpace represents a PTZ space.
type PTZSpace struct {
	URI    string `json:"uri"`
	XRange Range  `json:"x_range"`
	YRange Range  `json:"y_range,omitempty"`
}

// GetPTZNodes retrieves PTZ nodes from the device.
func (s *PTZService) GetPTZNodes(ctx context.Context) ([]PTZNode, error) {
	if s.client.endpoints.PTZ == nil {
		return nil, fmt.Errorf("onvif: PTZ service not available")
	}

	body := `<GetNodes xmlns="http://www.onvif.org/ver20/ptz/wsdl"/>`

	resp, err := s.client.soap.SendContext(ctx, &SOAPRequest{
		ServiceURL: s.client.endpoints.PTZ.String(),
		Body:       body,
	})
	if err != nil {
		return nil, fmt.Errorf("onvif: GetPTZNodes failed: %w", err)
	}

	var result struct {
		XMLName xml.Name `xml:"GetNodesResponse"`
		PTZNode []struct {
			Token               string `xml:"token,attr"`
			Name                string `xml:"Name"`
			FixedHomePosition   bool   `xml:"FixedHomePosition"`
			GeoMove             bool   `xml:"GeoMove"`
			MaximumNumberOfPresets int `xml:"MaximumNumberOfPresets"`
			HomeSupported       bool   `xml:"HomeSupported"`
		} `xml:"PTZNode"`
	}
	if err := ParseResponseBody(resp.Body, &result); err != nil {
		return nil, err
	}

	nodes := make([]PTZNode, 0, len(result.PTZNode))
	for _, n := range result.PTZNode {
		nodes = append(nodes, PTZNode{
			Token:               n.Token,
			Name:                n.Name,
			FixedHomePosition:   n.FixedHomePosition,
			GeoMove:             n.GeoMove,
			MaximumNumberOfPresets: n.MaximumNumberOfPresets,
			HomeSupported:       n.HomeSupported,
		})
	}
	return nodes, nil
}

// GetPTZConfigurations retrieves PTZ configurations.
func (s *PTZService) GetPTZConfigurations(ctx context.Context) ([]PTZConfiguration, error) {
	if s.client.endpoints.PTZ == nil {
		return nil, fmt.Errorf("onvif: PTZ service not available")
	}

	body := `<GetConfigurations xmlns="http://www.onvif.org/ver20/ptz/wsdl"/>`

	resp, err := s.client.soap.SendContext(ctx, &SOAPRequest{
		ServiceURL: s.client.endpoints.PTZ.String(),
		Body:       body,
	})
	if err != nil {
		return nil, fmt.Errorf("onvif: GetPTZConfigurations failed: %w", err)
	}

	var result struct {
		XMLName xml.Name `xml:"GetConfigurationsResponse"`
		PTZConfiguration []struct {
			Token    string `xml:"token,attr"`
			Name     string `xml:"Name"`
			UseCount int    `xml:"UseCount"`
			NodeToken string `xml:"NodeToken"`
			DefaultAbsolutePantTiltPositionSpace string `xml:"DefaultAbsolutePantTiltPositionSpace"`
			DefaultAbsoluteZoomPositionSpace     string `xml:"DefaultAbsoluteZoomPositionSpace"`
			DefaultContinuousPanTiltVelocitySpace string `xml:"DefaultContinuousPanTiltVelocitySpace"`
			DefaultContinuousZoomVelocitySpace   string `xml:"DefaultContinuousZoomVelocitySpace"`
			DefaultPTZTimeout string `xml:"DefaultPTZTimeout"`
		} `xml:"PTZConfiguration"`
	}
	if err := ParseResponseBody(resp.Body, &result); err != nil {
		return nil, err
	}

	configs := make([]PTZConfiguration, 0, len(result.PTZConfiguration))
	for _, c := range result.PTZConfiguration {
		configs = append(configs, PTZConfiguration{
			Token:               c.Token,
			Name:                c.Name,
			UseCount:            c.UseCount,
			NodeToken:           c.NodeToken,
			DefaultAbsolutePantTiltPositionSpace: c.DefaultAbsolutePantTiltPositionSpace,
			DefaultAbsoluteZoomPositionSpace:     c.DefaultAbsoluteZoomPositionSpace,
			DefaultContinuousPanTiltVelocitySpace: c.DefaultContinuousPanTiltVelocitySpace,
			DefaultContinuousZoomVelocitySpace:   c.DefaultContinuousZoomVelocitySpace,
			DefaultPTZTimeout:   c.DefaultPTZTimeout,
		})
	}
	return configs, nil
}

// GetPTZConfigurationOptions retrieves PTZ configuration options for a configuration.
func (s *PTZService) GetPTZConfigurationOptions(ctx context.Context, configToken string) (*PTZConfigurationOptions, error) {
	if s.client.endpoints.PTZ == nil {
		return nil, fmt.Errorf("onvif: PTZ service not available")
	}

	body := fmt.Sprintf(`<GetConfigurationOptions xmlns="http://www.onvif.org/ver20/ptz/wsdl">
  <ConfigurationToken>%s</ConfigurationToken>
</GetConfigurationOptions>`, escapeXML(configToken))

	resp, err := s.client.soap.SendContext(ctx, &SOAPRequest{
		ServiceURL: s.client.endpoints.PTZ.String(),
		Body:       body,
	})
	if err != nil {
		return nil, fmt.Errorf("onvif: GetPTZConfigurationOptions failed: %w", err)
	}

	type configurationOptions struct {
		Spaces     PTZSpaces
		PTZTimeout struct {
			Min string
			Max string
		}
	}
	var result struct {
		XMLName                 xml.Name              `xml:"GetConfigurationOptionsResponse"`
		PTZConfigurationOptions *configurationOptions `xml:"PTZConfigurationOptions"`
		Options                 *configurationOptions `xml:"Options"`
	}
	if err := ParseResponseBody(resp.Body, &result); err != nil {
		return nil, err
	}

	options := result.PTZConfigurationOptions
	if options == nil {
		options = result.Options // Some devices use Options instead of PTZConfigurationOptions.
	}
	if options == nil {
		return nil, fmt.Errorf("onvif: GetConfigurationOptions response missing PTZ configuration options")
	}
	return &PTZConfigurationOptions{
		Spaces: options.Spaces,
		PTZTimeout: Range{
			Min: ptzTimeoutSeconds(options.PTZTimeout.Min),
			Max: ptzTimeoutSeconds(options.PTZTimeout.Max),
		},
	}, nil
}

var ptzTimeoutDuration = regexp.MustCompile(`^P(?:([0-9]+)D)?(?:T(?:([0-9]+)H)?(?:([0-9]+)M)?(?:([0-9]+(?:\.[0-9]*)?|\.[0-9]+)S)?)?$`)

// PTZ timeouts are elapsed durations. Ignore unknown or calendar-dependent
// bounds so that they do not prevent reading the movement spaces.
func ptzTimeoutSeconds(value string) float64 {
	value = strings.TrimSpace(value)
	parts := ptzTimeoutDuration.FindStringSubmatch(value)
	if parts == nil || strings.HasSuffix(value, "T") {
		return 0
	}
	var seconds float64
	for i, unit := range []float64{86400, 3600, 60, 1} {
		part := parts[i+1]
		if part == "" {
			continue
		}
		n, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0
		}
		seconds += n * unit
	}
	if math.IsInf(seconds, 0) {
		return 0
	}
	return seconds
}

// PTZSendAuxiliaryCommand sends an auxiliary command to the PTZ device.
func (s *PTZService) PTZSendAuxiliaryCommand(ctx context.Context, profileToken, auxiliaryData string) (string, error) {
	if s.client.endpoints.PTZ == nil {
		return "", fmt.Errorf("onvif: PTZ service not available")
	}

	body := fmt.Sprintf(`<PTZSendAuxiliaryCommand xmlns="http://www.onvif.org/ver20/ptz/wsdl">
  <ProfileToken>%s</ProfileToken>
  <AuxiliaryData>%s</AuxiliaryData>
</PTZSendAuxiliaryCommand>`, profileToken, auxiliaryData)

	resp, err := s.client.soap.SendContext(ctx, &SOAPRequest{
		ServiceURL: s.client.endpoints.PTZ.String(),
		Body:       body,
	})
	if err != nil {
		return "", fmt.Errorf("onvif: PTZSendAuxiliaryCommand failed: %w", err)
	}

	var result struct {
		XMLName xml.Name `xml:"PTZSendAuxiliaryCommandResponse"`
		AuxiliaryData string `xml:"AuxiliaryData"`
	}
	if err := ParseResponseBody(resp.Body, &result); err != nil {
		return "", err
	}

	return result.AuxiliaryData, nil
}
