# Keymap documents

Each instance has one `avd/mas_<i>.avd/modavd-keymap.json`. Renaming the instance leaves the path intact, and cloning the instance copies the document. A missing file starts at revision 0 with no profiles and mapping disabled.

Use `modavd --root <root> keymap` followed by one of these actions. Pass input files to standard input as UTF-8 JSON. The output is a single UTF-8 JSON object by default. Add `--json` for the standard CLI result envelope.

| Action | Input | Output |
| --- | --- | --- |
| `version` | | Supported `schemaVersion` and `maxBytes` |
| `validate [--exchange]` | Instance document, or exchange file with `--exchange` | Validated object |
| `get <i>` | | Instance document |
| `save <i> --expect-revision N` | Full draft with revision N | Saved document |
| `import <i> --expect-revision N` | Exchange file | Saved document with new profile and binding IDs |
| `replace <i> --expect-revision N --profile ID` | Exchange file containing one profile | Saved document with a backup of the old profile |
| `undo-replace <i> --expect-revision N` | | Saved document with the old profile restored |
| `export <i> [--profile ID]` | | Exchange file containing all profiles, or one selected profile |

Use the revision from the last read or successful write for `N`. Each successful write advances the revision by one. A concurrent change returns exit code 5 with reason `revision_conflict` in the JSON error details. Reload the document before applying the draft again. The instance file records the requested settings. The emulator window reports the revision actually applied.

Import creates independent copies and adds a suffix to colliding names. It leaves the current selection and enable setting intact. Replace preserves the target ID, creates new binding IDs, and disables mapping when the target was selected. Undo restores the original profile and its previous enable setting in a new revision. The next successful write consumes or replaces the one backup.

When launching a windowed instance, the manager and CLI pass its root, instance index, and absolute document path in `MODAVD_KEYMAP_MANAGED_CONTEXT`. The editor saves to the instance when all three match the current launch settings. When a standalone snapshot is selected, the settings differ, or an older manager omits the ownership context, the new emulator can still read the profile and **Save a copy** of edits. Restart the instance with the matching manager to save directly to it.

## Version 1 fields

An instance document has `schemaVersion`, `revision`, `activeProfileId`, `enabled`, and `profiles`. Field names are case-sensitive. An empty `activeProfileId` means no selection. `showHints` and `hintOpacity` are optional on input and default to false and 0.75. Replacement adds an optional `replacementBackup` with `profile`, `replacedRevision`, and `enabled`. Undo keeps the current enable setting if an older backup omits `enabled`. The CLI manages this backup and never uses a backup submitted in a draft.

An exchange file has `format: "modavd-keymap"`, `schemaVersion: 1`, and a nonempty `profiles` array. [Example exchange file](testdata/example.modavd-keymap.json). It carries the mapping definitions only. Native import expects this format.

Each profile has an `id`, a `name`, a `viewport`, and `bindings`. `application.packageName` is optional metadata for classification. The viewport has `displayId: 0`, `width` and `height` in content pixels, and `rotation` in clockwise degrees (0, 90, 180, or 270). Each binding has its own `id`, `trigger`, and `action`.

The manager defaults a new profile's reference viewport to the instance's canvas size and startup orientation. If the emulator reports a reference mismatch for a portrait profile created by an older manager, select **Adapt to current view** in the emulator's editor. Check the control positions before saving. The reference viewport must match the current display rotation.

| Trigger `type` | Fields |
| --- | --- |
| `button` | `device` is `keyboard` or `mouse`, `code` is the key or button, and optional `modifiers` contains distinct `Control`, `Shift`, and `Alt` |
| `modifier` | `key` is `Control`, `Shift`, or `Alt`. `mode` is `isolatedTap` or `immediateHold` |
| `directional` | `up`, `down`, `left`, and `right` each name a distinct ordinary keyboard key |

Keyboard codes are `KeyA` to `KeyZ`, `Digit0` to `Digit9`, `Enter`, `Space`, `Tab`, `Escape`, `Backspace`, and `ArrowUp`, `ArrowDown`, `ArrowLeft`, and `ArrowRight`. Mouse codes are `MouseRight`, `MouseBack`, and `MouseForward`.

| Action `type` | Fields |
| --- | --- |
| `tap` | `point` and `durationMs` |
| `hold` | `point` |
| `swipe` | Distinct `from` and `to` points, and `durationMs` |
| `sequence` | Ordered `steps` array. Use with a `button` trigger |
| `joystick` | `center` and `radius`. Use with a `directional` trigger |
| `ldPlayerJoystick` | `center` and `radius`. Use with a `directional` trigger. Preserves the touch movement and key release behavior of the default LDPlayer directional wheel. |
| `systemKey` | `key` is `BACK` or `HOME` |

Points are two-element arrays `[x, y]` with values from 0 to 1 across the content area. The joystick radius is a fraction of the shorter content edge, greater than 0 and at most 0.5. The full circle must fit in the reference viewport. Durations are whole milliseconds from 1 through 10000. An isolated modifier tap supports one-shot actions. An immediate modifier hold requires `hold` and conflicts with any combination using that modifier. Windows-reserved combinations are invalid.

A sequence has 1 to 64 steps, at least one `tap`, and a total duration of up to 60000 milliseconds. A `tap` step has `type`, `point`, and `durationMs`. A `wait` step has `type` and `durationMs`. Pressing the trigger button starts the sequence once. The sequence continues after release. Auto-repeat and another press of the same button during the sequence have no effect. Losing focus, pausing, using the emergency stop, reloading, opening the editor, or changing the viewport cancels the sequence. To enable a profile containing sequences, use a Windows build of ModAVD with `sequence` support. Older managers reject instance documents and exchange files that contain `sequence`.

The file limit is 8 MiB, with up to 128 profiles and 256 bindings per profile. IDs use 1 to 64 ASCII letters, digits, underscores, or hyphens. Profile names have up to 128 Unicode characters. Viewport width and height are positive integers up to 16384.

## Vendor import

In the manager, choose **Import vendor profile**. LDPlayer is selected by default. Choose the original KMP file and click **Preview**. The wizard reads the dimensions from the file and uses a fixed rotation of 0°. MuMu supports preview only. Choose the JSON file and enter the original display dimensions and rotation. The preview shows the conversion result for each control. Import uses the same file and options. Confirm omissions to import a partial profile. New copies start inactive, and partial profiles keep their omitted row numbers and reason codes in `vendorOrigin`. The package name is classification metadata. Imports use action positions and the ModAVD hint style. A controlled LDPlayer export showed hint offsets affect the on-screen label while leaving the guest touch point unchanged within a pixel.

On Windows, you can also set **Read from** to **Local emulator**, then select an installation, a source instance, and a profile. LDPlayer lists shared custom KMP files in the installation's data folder for apps recorded by the source instance. MuMu lists JSON profiles shared by the installation, regardless of the apps installed in the source instance. ModAVD reads files on the host. If discovery cannot find your installation, instance, or profile, select **Profile file** to choose the original file.

| File format | Accepted controls |
| --- | --- |
| LDPlayer JSON KMP | Custom schema 0 profiles with an exact package and a fixed landscape display at rotation 0. Explicit dimensions must match the file. Under the standard keyboard settings, ordinary A–Z, top-row digits, and Space with three stationary curve points convert to touch holds. A stationary two-point curve must have a first timing field of 0 and a second of 2 through 11 ms. |
| MuMu JSON with `info`, `keymaps`, and `param` | Preview identifies rows. Control behavior awaits source verification. |

LDPlayer `ClassKeyboardPoint` converts to a fixed-point `hold` when the type is 0, all four press and release duration fields are zero, and the control has no second key. The reference viewport is fixed in landscape orientation. Conversion uses the position in `point`. Fixed-point controls also support the verified global settings and trailing package wildcards such as `org.example.*`. Wildcard imports omit `application.packageName`. In a 2560×1440 LDPlayer probe, D, Space, and the top-row 1 key held a contact at the source coordinates until key release.

For letters and digits, select the US-QWERTY check box if the source and target layouts use those key positions. The CLI option is `--keyboard-layout us-qwerty`. Space can be converted without this confirmation.

The CLI preview reports `sourceVersion` as `unknown` because the file format alone does not identify the installed emulator version. KMP rows for macros, moving curves, keyboard chords, and other controls stay out of the candidate. Conversion does not run a source emulator or a macro.

The LDPlayer preview can label fixed points, tap sequences, key references, key release actions, multi-touch, and mouse input. When a key reference uniquely matches a trigger in the source profile, the preview shows the target row number. The preview omits the source macro text.

The two-tap macros with waits of 12, 30, or 163 milliseconds in the tested LDPlayer profile remain preview-only. In rapid bursts of 3 to 6 presses, LDPlayer kept every trigger and produced 6 to 12 taps. ModAVD's `sequence` ignores another press of the same binding during playback. The preview reports the incompatible behavior.

In the LDPlayer probe, the left and right bracket keys produced 3 and 4 touches when pressed separately. When both keys were held, the later press moved the first three shared touches. Releasing the left bracket first lifted the first three touches. Releasing the right bracket first lifted all four. Both rows remain preview-only.

In the test profile, A and S reference the bracket controls. Releasing either key lifts the touches and then produces another tap. Tests at two host cursor positions showed that the first tap from Q or E follows the cursor. Q then makes 3 touches and E makes 4. After those touches lift, both keys tap the same fixed point. These controls remain preview-only.

The default directional wheel saved by the LDPlayer 14.0.39.0 editor converts to `ldPlayerJoystick`. The source control must be `ClassKeyboardDisc` type 0 with default keyboard settings and four distinct ordinary keys. Conversion calculates the radius in pixels using the source width, then normalizes it to the shorter edge. The full circle must fit within the display. The preview reports out-of-bounds controls, other modes, and unknown settings. Convertible controls with shared keys are omitted as conflicts. The check includes the second key of a chord.

Enabling a profile with `ldPlayerJoystick` requires a ModAVD emulator that supports LDPlayer directional wheels. An older emulator can keep using the current profile with ordinary actions while the imported copy remains unselected. Selecting a profile with the new action pauses mapping. The emulator reports that it cannot read or apply the profile.

Older Managers reject files containing the new action, even when the profile is unselected. They can still read partial imports that contain only existing actions, such as a profile that keeps ordinary buttons after an out-of-bounds wheel is omitted.

On LDPlayer 14.0.39.0, Q, W, Space, 1, and 2 produced touch holds with three stationary curve points. Native two-point exports had a second timing field of 2 ms for Y, 7 ms for J and U, and 11 ms for I. Each key held its contact for the actual key press. Two-point conversion uses the range bounded by those samples.

In the CLI, feed the source file through standard input. Use the same reference options for preview and import.

```text
modavd keymap preview-import --vendor ldplayer --rotation 0 --keyboard-layout us-qwerty
modavd keymap import 1 --expect-revision 0 --vendor ldplayer --rotation 0 --keyboard-layout us-qwerty --allow-partial
```

For a local emulator, list the installations, instances, and profiles in order. This example imports an LDPlayer profile from source instance 2 to ModAVD instance 1.

```text
modavd keymap sources --vendor ldplayer
modavd keymap sources --vendor ldplayer --source-install INSTALL
modavd keymap sources --vendor ldplayer --source-install INSTALL --source-index 2
modavd keymap preview-import --vendor ldplayer --source-install INSTALL --source-index 2 --source-file FILE --rotation 0 --keyboard-layout us-qwerty
modavd keymap import 1 --expect-revision 0 --vendor ldplayer --source-install INSTALL --source-index 2 --source-file FILE --source-hash HASH --rotation 0 --keyboard-layout us-qwerty --allow-partial
```

Use the listed `id` values for `INSTALL` and `FILE`. Use the preview's `sourceHash` for `HASH`. If the source file changes, preview it again before importing.
