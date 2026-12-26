package engine

import (
	"fmt"
	"math"
	"strings"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
)

// prepareDriverWrite binds the command to a single addressable target.
// The original command remains the source of the audit and dead letter.
func prepareDriverWrite(cmd core.WriteCommand, caps core.DriverCapabilities, tags []core.TagConfig, cache *LatestCache) (core.WriteCommand, error) {
	if strings.TrimSpace(cmd.Driver) == "" || strings.TrimSpace(cmd.Tag) == "" {
		return cmd, fmt.Errorf("driver and tag are required")
	}
	if cmd.RequestID != "" && !core.ValidWriteRequestID(cmd.RequestID) {
		return cmd, fmt.Errorf("invalid request_id")
	}
	switch caps.EffectiveWriteRoute() {
	case core.WriteRouteDriverTag:
		if cmd.Device != "" {
			return cmd, fmt.Errorf("driver does not support device-specific writes")
		}
	case core.WriteRouteDeviceTag:
		if strings.TrimSpace(cmd.Device) == "" {
			return cmd, fmt.Errorf("device is required for this driver")
		}
	default:
		return cmd, fmt.Errorf("driver does not support writes")
	}
	if !cache.matchesWriteTarget(cmd.Driver, cmd.Device, cmd.Tag) {
		return cmd, fmt.Errorf("ambiguous or unmatched device for tag %q", cmd.Tag)
	}
	tag, err := writableTag(tags, cmd.Tag)
	if err != nil {
		return cmd, err
	}
	return encodeWrite(cmd, tag)
}

// encodeWrite verifies the configured width before the driver selects its
// protocol operation. A float engineering input may address a scaled integer
// only if the inverse transform yields an exactly encodable integer.
func encodeWrite(cmd core.WriteCommand, tag *core.TagConfig) (core.WriteCommand, error) {
	dt := cmd.Type
	if tag != nil && tag.Type != "" {
		var ok bool
		dt, ok = core.ParseDataType(tag.Type)
		if !ok {
			return cmd, fmt.Errorf("unsupported configured type %q", tag.Type)
		}
	}
	scaled := tag != nil && !cmd.Raw && (tag.Scale != 0 || tag.Offset != 0) && dt >= core.TypeInt8 && dt <= core.TypeFloat64
	scaledInteger := scaled && dt >= core.TypeInt8 && dt <= core.TypeUint64
	floatEngineering := scaledInteger && cmd.Type == core.TypeFloat64
	if cmd.Type != dt && !floatEngineering {
		return cmd, fmt.Errorf("write type %s does not match tag type %s", cmd.Type, dt)
	}
	inputType := cmd.Type
	if scaledInteger {
		// A Go caller can supply fractional engineering units directly.
		// JSON commands declare such inputs as float64.
		if _, ok := cmd.Value.(float64); ok {
			inputType = core.TypeFloat64
		}
	}
	value, err := inputType.CheckedWriteValue(cmd.Value)
	if err != nil {
		return cmd, err
	}
	cmd.Value = value
	if !scaled {
		return cmd, nil
	}
	return scaledWrite(cmd, tag, dt, scaledInteger)
}

func scaledWrite(cmd core.WriteCommand, tag *core.TagConfig, dt core.DataType, integer bool) (core.WriteCommand, error) {
	// InvertTransform uses float64. Reject integer conversions outside
	// its consecutive-integer range on either side of that operation.
	if integer && math.Abs(util.ToFloat64(cmd.Value)) >= 1<<53 {
		return cmd, fmt.Errorf("unsafe scaled integer input; supply an exact raw value")
	}
	raw := util.InvertTransform(cmd.Value, tag.Scale, tag.Offset)
	var err error
	cmd.Value, err = dt.CheckedWriteValue(raw)
	if err != nil {
		return cmd, fmt.Errorf("invalid device value after scale/offset: %w", err)
	}
	// The driver must not invert a verified device value a second time.
	cmd.Type, cmd.Raw = dt, true
	return cmd, nil
}
