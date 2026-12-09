// SPDX-License-Identifier: MIT

package sharedws

import (
	"encoding/json"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/syncengine"
)

// Preferences travel inside the dataset, and part of them describes the
// device rather than the household: which server it talks to, whether sync
// and AI are switched on. Devices of one account agree on those, but two
// people sharing a workspace do not. Each device keeps its own values when it
// takes a synced copy, so without localizing them first a received copy never
// matches the one the device then holds, and the two devices would keep
// republishing their whole copies over each other.

// PrefsSettingKey is the dataset setting that holds preferences.
const PrefsSettingKey = "cashflux:prefs"

// DevicePrefKeys are the preference fields that belong to this device, not to
// the shared workspace. They match the fields a synced import keeps.
var DevicePrefKeys = []string{
	"serverMode", "serverUrl", "serverToken", "serverCsrf",
	"connectionSegment", "backendDisabled", "aiDisabled", "aiProxyDisabled",
}

// LocalizeDevicePrefs returns remote preferences JSON with every device field
// taken from local instead: set to local's value, or removed when local has
// none. All other preferences keep the remote values. Empty remote stays
// empty. A remote record that cannot be read is replaced by local as a whole:
// the household data still arrives, and another device's server or sign-in
// can never be taken over with it.
func LocalizeDevicePrefs(remote, local string) (string, error) {
	if remote == "" {
		return "", nil
	}
	mine := map[string]any{}
	if local != "" {
		if err := json.Unmarshal([]byte(local), &mine); err != nil {
			return "", fmt.Errorf("read this device's preferences: %w", err)
		}
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(remote), &fields); err != nil || fields == nil {
		return local, nil
	}
	for _, key := range DevicePrefKeys {
		if v, ok := mine[key]; ok {
			fields[key] = v
		} else {
			delete(fields, key)
		}
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return "", fmt.Errorf("write shared preferences: %w", err)
	}
	return string(out), nil
}

// LocalizeDatasetDevicePrefs applies LocalizeDevicePrefs to the preferences
// inside dataset JSON. A dataset without preferences is returned unchanged.
func LocalizeDatasetDevicePrefs(dataset []byte, local string) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(dataset, &top); err != nil {
		return nil, fmt.Errorf("read shared dataset: %w", err)
	}
	raw, ok := top["settingsState"]
	if !ok {
		return dataset, nil
	}
	var settings map[string]string
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, fmt.Errorf("read shared dataset settings: %w", err)
	}
	remote, ok := settings[PrefsSettingKey]
	if !ok {
		return dataset, nil
	}
	localized, err := LocalizeDevicePrefs(remote, local)
	if err != nil {
		return nil, err
	}
	if localized == remote {
		return dataset, nil
	}
	settings[PrefsSettingKey] = localized
	if top["settingsState"], err = json.Marshal(settings); err != nil {
		return nil, err
	}
	return json.Marshal(top)
}

// LocalizeBatchDevicePrefs applies LocalizeDevicePrefs to a sync batch: the
// whole copy of a snapshot batch, and the preferences record of a record
// batch.
func LocalizeBatchDevicePrefs(plain []byte, local string) ([]byte, error) {
	batch, err := syncengine.DecodeChangeBatch(plain)
	if err != nil {
		return nil, err
	}
	changed := false
	if batch.Kind == syncengine.BatchKindSnapshot && len(batch.SnapshotJSON) > 0 {
		snapshot, err := LocalizeDatasetDevicePrefs(batch.SnapshotJSON, local)
		if err != nil {
			return nil, err
		}
		batch.SnapshotJSON = snapshot
		changed = true
	}
	for i := range batch.Changes {
		c := &batch.Changes[i]
		if c.Table != "settingskv" || c.ID != PrefsSettingKey {
			continue
		}
		for _, image := range []*json.RawMessage{&c.Before, &c.After} {
			if len(*image) == 0 || string(*image) == "null" {
				continue
			}
			var remote string
			if err := json.Unmarshal(*image, &remote); err != nil {
				return nil, fmt.Errorf("read shared preferences change: %w", err)
			}
			localized, err := LocalizeDevicePrefs(remote, local)
			if err != nil {
				return nil, err
			}
			if *image, err = json.Marshal(localized); err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if !changed {
		return plain, nil
	}
	return batch.Encode()
}
