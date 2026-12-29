# Advanced settings and post-boot tuning

[简体中文](../zh/advanced.md) | **English** · [Back to README](../../README.en.md) · [Documentation](README.md)

This guide covers ADB port conventions, process and logging architecture, host scheduling optimizations, and manual `modavd.toml` switches for power users and developers. For everyday settings, see [Instance settings](instances.md).

## ADB and ports

These conventions match AUTO-MAS. Linux does not register instances with port `5037` by default (see the [Linux x64 guide](linux.md)).

### Servers and port allocation

| Purpose | `mas-avd.json` key | Default | Notes |
| --- | --- | --- | --- |
| Private ADB server | `adbServerPort` | `20050` | Used exclusively by `modavd` commands. |
| Script ADB server | `scriptAdbServerPort` | `20049` | Used by AUTO-MAS, MAA and scripts via `adb_address`. |
| Default ADB (`5037`) sharing | `shareDefaultAdbServer` | `true` (Win/macOS); `false` (Linux) | Only while a `5037` server is already running, the boot guardian registers online instances every 30 s as `emulator-<console port>` (never starts `5037`). |
| Instance port base | `portBase` | `20000` | For instance `i` (`0–9`, excluding `5`): console `base + 10×i`, ADB `+1`, gRPC `+2`. |

- After the last instance in this root shuts down, the manager tries to stop the **private ADB server** if no instance is starting or being created. The next boot starts it again. Closing the manager alone leaves the server running. The script server and port `5037` are unaffected.
- **If the script ADB server is killed externally**: The boot guardian restarts it only if it was previously running and re-registers the instance as `emulator-<console port>`. Scripts should still ensure `modavd servers` is running and target devices explicitly with `-s <adb_address>`.
- **Isolating extra roots (`portBase`)**: Development or test roots can set a custom `portBase` (a multiple of `100` in `1100–49000`, excluding `5500`) together with custom `adbServerPort` and `scriptAdbServerPort` (neither `20049`/`20050` nor inside the `20000` instance range).
  - Shut down all instances before changing `portBase`. Do not register a root with a custom `portBase` in AUTO-MAS.
  - Legacy configurations using `5500` or `49100–65400` still allow status checks and shutdown, but block new starts (`invalid_argument`).

### Accessing local services from an instance

After updating both the manager and the new engine, restart each instance. Direct connections through `10.0.2.2` or other loopback addresses will then be blocked for the following ports.

- The private and script ADB servers configured at startup, plus the console, ADB and gRPC ports of all valid instance indices. The default port plan and `5037` are also protected, even when default ADB registration is off.
- The local TCP port of any updated manager sharing the same user settings directory. This works if the manager starts later, restarts on a different port or uses `--port`. When it exits, local services can reuse ports outside the fixed list.

Use other ports for per-app proxies and local services. The host can still use ADB, port forwarding and automation tools. Restart instances after changing the port configuration. This protection covers direct loopback connections from the new engine. It does not cover custom ADB or instance ports in other installations, LAN services, connections relayed by proxies or the classic engine.

## Processes and logs

- **Detached process lifecycle**: The emulator, ADB servers and host logcat capture launch via an immediately exiting helper process. Stopping `modavd` (Ctrl+C or MCP disconnect) never terminates running emulators.
- **Vulkan overlay suppression (Windows)**: By default, launcher processes disable Vulkan capture/overlay layers from OBS, RTSS, Heybox, WeGame, Epic Online Services and Steam while keeping GPU selection intact.
  - Set `MODAVD_DISABLE_VULKAN_OVERLAYS=0` before launch to keep overlays for recording or debugging.
  - No switches are added if any of `ANDROID_EMU_RENDERDOC`, `VK_INSTANCE_LAYERS`, `VK_LOADER_LAYERS_ENABLE`, `VK_LOADER_LAYERS_ALLOW` or `VK_LOADER_LAYERS_DISABLE` is already set.
- **Host logcat capture**: On Windows, both engines collect logcat even outside diagnostic mode. A separate `modavd` process writes to `logs\logcat-mas_<i>-<time>.txt` and exits after qemu stops. Each segment ends at the first newline at or after `256 MiB`. Each ordinary instance keeps up to 10 closed segments. These share a `512 MiB` limit with other ordinary log history in the same installation. Cleanup removes the oldest files first. Active files are excluded, so the `logs` folder can be larger. See [Diagnostic mode](manager.md#diagnostic-mode).
  - The helper cleans up old logs in the background once capture starts. Next reuses buffer settings successfully applied during the same boot and reapplies them on reconnect or when the diagnostic policy changes.
- **Boot guardian**: Starts per booted instance outside the process tree and exits with qemu. Reapplies post-boot tuning and guest library patches if Android restarts internally, without launching a new emulator.
- **Boot screen**: On Windows, Next skips the closing animation once startup is complete, the window is enabled and the emulator has released its input block. The existing timeout and recovery path still applies if input has not been restored.
- **Concurrency locks**: Per-instance operations serialize via `<root>\avd\.mas_<i>.{start,boot,stop}.lock`; starts wait for prior starts/stops, while stop may interrupt a starting instance.

## Host scheduling and game optimizations

Unless noted otherwise, these optimizations target Windows. Priority, EcoQoS and CPU pinning apply to both engines. `sync_io` is Classic only. Next always uses `ioeventfd=off`, without an idle-state table or a busy loop.

| Mechanism | Platform | Behavior | Opt-out |
| --- | --- | --- | --- |
| Process priority | Windows | Sets QEMU priority to Above Normal. On a cold start, Next sets it as soon as the manager verifies the launcher's QEMU child. The manager applies it again with the other scheduling settings after boot. | — |
| L3 cache pinning | Windows | Active only on asymmetric L3 CPUs (e.g. 7950X3D, Ryzen AI 300). Picks the CCD with the highest free share able to fit the instance's vCPUs (counting all running qemu processes host-wide). | — |
| Sync small-write I/O (`sync_io`) | Windows Classic | Passes `-global virtio-blk-pci.ioeventfd=off` and a per-CPU-count ACPI idle table `modavd-cst.aml` (busy-waits up to 200 µs for disk I/O) without changing durability semantics. Falls back to `mas-idlepoll.sh` bounded by spare logical cores. | `sync_io = false` / `MODAVD_SYNC_IO=0` |
| Download disk (`download_disk`) | Windows | Mounts Arknights (official/Bilibili, latter untested) and Arknights: Endfield download folders onto `/data/local/tmp/modavd-dldisk/<short>/dl.img` (16 GB max sparse image), committing every 3 s so fsync-heavy downloads jump from ~`8–11 MiB/s` to ~`73–95 MiB/s` (up to ~6 GB peak overhead; skipped when <2 GB free). Force-killing the emulator loses at most 3 s of download progress. Unfinished downloads in the plain folder are copied to the disk first and resume there at the next launch, with the originals kept as a fallback. If the copy would leave less than 2 GB free, the game stays in the plain folder. Turning the disk off moves its progress back, unless the plain folder has separate, newer progress, in which case both are kept. | `download_disk = false` / `MODAVD_DL_DISK=0` |
| Resource watch (`resource_watch`) | Windows | Read-only watcher for `*.idx`, `hot_update_list.json` and `persistent_res_list.json` in Arknights' `Bundles`, logging changes and load errors to the guest log. | `resource_watch = false` / `MODAVD_RES_WATCH=0` |
| Launch prefetch (`launch_prefetch`) | Windows | Records up to 400 MiB of startup file ranges after 2 min of foreground play (stored in `/data/local/modavd-prefetch/`), replayed at low priority after boot (`start --launch` prefetches only the target app). On guests <3.5 GiB reserves 512 MiB and caps at 200 MiB; skips under high memory pressure or zram ≥ 90%. | `launch_prefetch = false` / `MODAVD_LAUNCH_PREFETCH=0` |
| Star Rail Vulkan preset | Windows | Pre-writes `vulkancaps.bin` and `customvulkancaps.bin` for Honkai: Star Rail (official/Bilibili, latter untested) when no display mode is chosen yet, preventing OpenGL ES startup crashes. Never modifies running games or user choices. | — |

## `modavd.toml`

Each instance folder contains `<root>\avd\mas_<i>.avd\modavd.toml` for advanced switches (mostly hand-edited; a few also have CLI/UI controls).

- **Defaults**: Omitting a key or setting `"auto"` follows the current release's recommendation; explicit `true`/`false`, `"on"`/`"off"`, or lists pin the setting. Copied on clone and removed on delete.
- **When read**: Once per start (changes apply next boot). Deleting the file resets everything to `auto`.
- **Precedence**: Valid non-`auto` environment variable > `modavd.toml` > built-in `auto` default.
- **Safety and privacy**: Syntax errors treat the whole file as `auto`; unknown keys or values ignore only that line with a warning and never block startup. Problem reports include only a sanitized effective-settings summary (the `captive_portal_https_url` URL is omitted from logs and summaries).

### Switch reference

| Section & key | Engine | Current `auto` | Environment variable | Platform & effect |
| --- | --- | --- | --- | --- |
| `[emulator] whpx_kernel_irqchip` | Classic | Hand off to hypervisor (Win 10/11) | `ANDROID_EMU_WHPX_KERNEL_IRQCHIP` | Windows only. `auto`/`on` sets `2` (WHPX); `off` sets `0` (QEMU fallback). |
| `[emulator] host_gpu` | Both | `"auto"` | — | Windows only. Choose the physical GPU for this instance in the instance settings, or write a stable key returned by `/api/host-gpus`. If the selected card is unavailable, that start falls back to `auto` and records a warning. Takes effect at the next start. |
| `[emulator] next_host_composer` | New | `"on"` | — | Windows and Linux. The host composes the picture. To look into display corruption, set `"off"` to compose in Android. Takes effect at the next cold boot. |
| `[emulator] next_system_gpu_memory` | New | `"on"` on Windows, `"off"` on Linux | — | AMD graphics only. Lets games use more system memory once graphics memory is full, which helps most on integrated graphics. Off on Linux because KVM may fail to map this memory. If the picture breaks or games crash, set `"off"` to compare. Takes effect at the next cold boot. |
| `[emulator] next_gpu_check` | New | `"on"` | — | Windows and Linux. Before a start the engine checks that the graphics card and its driver are new enough, and refuses to start otherwise. If even the latest driver of the card does not meet the requirement (for example Intel graphics of the 6th to 10th generation) and you want to try graphics acceleration, set `"off"` to skip the check. The picture may break and games may crash. Takes effect at the next start. |
| `[emulator] next_cpu_xsave` | New | `"on"` | — | Windows only. If instances on Windows 10 with an AMD processor stop starting after an update, set `"off"`. Takes effect at the next start. |
| `[emulator] next_cpu_invariant_tsc` | New | `"on"` | — | Windows only. If instances still do not start with the previous switch off, set this `"off"` too. Android as a whole may get slower with it off, so set it back if it does not help. Takes effect at the next start. |
| `[emulator] next_gpu_low_latency` | New | `"on"` | — | Windows only. Hands drawing commands to the graphics card sooner, for a little more CPU. If some games stutter or look wrong, set `"off"` to compare. Takes effect at the next start. |
| `[emulator] next_window_gpu` | New | `"on"` | — | Windows only. Shows the picture in the window with the graphics card, which takes less CPU. If the window flickers, goes black or looks corrupted while a **Screenshot** is fine, set `"off"`. Takes effect the next time the window opens. |
| `[emulator] next_texture_compression` | New | `"on"` | — | Windows only. Keeps the ASTC textures of games in a compressed format on the graphics card, so games with many textures take much less graphics memory. Not used when the card does not support it. If colours or details of textures look wrong, set `"off"` to compare; with little graphics memory, games may then crash. Takes effect at the next start. |
| `[emulator] next_dns` | New | `"auto"` | — | Windows only. The DNS servers Android looks names up with. See below. |
| `[emulator] sync_io` | Classic | `true` | `MODAVD_SYNC_IO` | Windows only. See [sync I/O](#host-scheduling-and-game-optimizations). |
| `[host] qos_boost` | Both | `true` | `MODAVD_QOS_BOOST` | Windows only. Prevents Windows EcoQoS throttling of qemu. |
| `[host] data_prefetch` | Both | `true` | `MODAVD_DATA_PREFETCH` | Reads the first 2 GB of the data disk into the Windows file cache at startup. The immediate restart during creation skips this by default. Set true to keep it. Skipped below 4 GB of available memory. |
| `[guest] download_disk` | Both | `true` | `MODAVD_DL_DISK` | Windows only. See [download disk](#host-scheduling-and-game-optimizations). |
| `[guest] resource_watch` | Both | `true` | `MODAVD_RES_WATCH` | Windows only. See [resource watch](#host-scheduling-and-game-optimizations). |
| `[guest] launch_prefetch` | Both | `true` | `MODAVD_LAUNCH_PREFETCH` | Windows only. See [launch prefetch](#host-scheduling-and-game-optimizations). |
| `[guest] bridge_games` | Both | Classic: Onmyoji (7 channels), Ruyuan CN; new: Arknights (official) | `MODAVD_BRIDGE_GAMES` | Execution bridge package list; see below. |
| `[guest] ndk_fast_sigsegv` | Both | Classic: Arknights (official, Bilibili); new: empty | `MODAVD_NDK_FAST_SIGSEGV` | Disables `accurate-sigsegv` for listed games; see below. |
| `[guest] ndk_direct_chain` | Both | Classic: Arknights (official, Bilibili); new: empty | `MODAVD_NDK_DIRECT_CHAIN` | Enables direct block chaining for listed games; see below. |
| `[guest] gfx_watchdog_patch` | Classic | `true` | `MODAVD_GFX_WD_PATCH` | x86_64 instances only. Patches `/vendor/lib64/libandroidemu.so` to drop gfxstream's watchdog thread (saves 1–5% of a core). |
| `[guest] ndk_table_patch` | Classic | `true` | `MODAVD_NDK_TABLE_PATCH` | x86_64 instances only. Shrinks ARM L2 translation tables from 128 MiB to 32 MiB. Disable if games jumping to unaligned addresses crash. |
| `[guest] bake_lib_patches` | Classic | `true` | `MODAVD_BAKE_LIB_PATCHES` | x86_64 instances with the bridge only. Writes library patches into the instance overlay to skip mounting and zygote restart (~3 s faster boot). |
| `[guest] next_kernelsu` | New | Auto | — | Enabled by default on Windows Next Play. Linux Next Play can load KernelSU for Digitalis automatically. Profiles, custom names and linker aliases still require explicit `"on"` on Linux. On computers where KVM gives the guest IBT, the current module does not work and [Auto does not load it](linux.md#device-profiles-and-arm64-translation). KernelSU gives the guest `adb shell` root access. Apps have no grant by default. Set `"off"` to use the stock boot image and disable Digitalis. |
| `[guest] next_linker_alias` | New | off | — | Only for API 37 x86_64 Google Play instances on Linux Next. Set `next_linker_alias = true` and `next_kernelsu = "on"` to mount a copy of `linker64` with legacy symbol aliases for this instance on cold boot. KernelSU gives root access to the guest ADB shell. |
| `[guest] next_translator` | New | Prefer Digitalis on Windows and Linux | — | The ARM64 translator of the new engine's Google Play instances. Pin it with `"google"` or `"digitalis"`, or change it in the instance settings or with `modavd set <index> --next-translator`; takes effect on the next cold boot. [Auto on Linux](linux.md#digitalis) falls back to Google when Digitalis is unavailable and checks again on the next cold boot. On Windows, automatic selection requires Digitalis to match the package manifest. If the manifest or entry is unavailable or the digest differs, the manager explains the fallback to Google without recording a component failure. Only an explicit `"digitalis"` allows a verified custom build, reported as `custom` with a warning at startup. On Windows, the first cold boot after a component update keeps the verified version already installed. Once staged, the update takes effect on the next cold boot. Google is used, with the reason given, when the files are wrong, the mount fails, the last boot never finished or the check after the boot fails. For the last three, the same files are not tried again until they change or the setting is chosen again. A pinned `"digitalis"` that cannot be used is an error. Instances with the execution bridge keep the bridge. The new engine uses Google's unmodified library when running its translator. On Windows, `translator` in `modavd info <index> --json` is what the last cold boot actually used |
| `[guest] next_balloon` | New | `"on"` | — | Windows only. Needs KernelSU and QEMU free-page reporting. Returns idle memory to host; `"off"` disables the balloon device. |
| `[guest] next_app_root` | New | `false` | — | Windows only. Needs KernelSU. Controls app root access (mirrors `modavd app-root`). |
| `[guest] next_minitouch` | New | on | — | On Windows, allows `adb shell` to write only the primary touchscreen device (`virtio_input_multi_touch_1`) on new-engine Google Play instances so `minitouch` works with MAA and MaaFramework (ModAVD/ModAVD#333). Requires KernelSU; uses a dedicated SELinux type (`modavd_touch_device`) on the primary touchscreen node only while keeping SELinux enforcing and leaving normal apps, keyboards, power button and secondary virtual touch devices unchanged. Set `next_minitouch = "off"` under `[guest]` to keep the stock policy while KernelSU stays running, `"on"` to pin it on, or `"auto"` / omit it to follow the recommendation. Changes take effect at the next cold boot; existing instances pick it up on the next cold boot after the module update. |
| `[guest] next_wifi` | New | on | — | Windows new-engine Google Play instances show a connected Wi-Fi network in Android (named `VirtWifi`), unmetered and as fast as mobile data. Mobile data stays as a fallback and takes over when Wi-Fi is turned off. Because Android sees Wi-Fi, Google Play updates apps in the background; if your PC is on a metered connection, you may want to turn this off. Requires KernelSU. Set `next_wifi = "off"` under `[guest]` for mobile data only, `"on"` to pin it on, or `"auto"` / omit it to follow the recommendation. Changes take effect at the next cold boot; existing instances pick it up on the next cold boot after the module update. When it cannot be set up, the instance uses mobile data as before. |
| `[guest] captive_portal_https_url` | Both | Android’s own URL stays; Windows new-engine Google Play instances switch to Xiaomi’s only when the stock probe fails | — | Android’s HTTPS connectivity probe URL. See below. |

> [!NOTE]
> Boolean `MODAVD_*` env vars accept `1/0`, `on/off`, `true/false`, `yes/no` (case-insensitive) and `auto`. List env vars accept comma-separated package names, or `0` for an empty list.

### Mobile data warnings and limits

On Windows, the manager turns off Android's default mobile data warning and limit when a new-engine Google Play instance starts with KernelSU. Existing instances get the same one-time setup on their next boot. The manager leaves your own warnings and limits and all app notifications alone.

Turning off KernelSU does not undo the change. You can turn the warning back on in Android's **Data usage** settings. The manager will leave it on.

### UWB

On Windows, Google Play instances on the new engine have no UWB hardware. The manager turns UWB off when creating an instance or on the first cold boot after an upgrade. This works with KernelSU off. Once Android saves the setting, it stops looking for the UWB service every second starting with the next cold boot.

If you shut down before Android saves the setting, the manager tries again on the next cold boot. Restarting Android alone skips this step. Once the manager confirms the setting was saved, it leaves any later changes you make alone.

### Game lists and guest library patches

The three lists below only matter for instances with the [execution bridge](https://modavd.github.io/en/archive/bridge). A custom list **completely replaces** the recommended list—include defaults you still want active. Package names allow letters, digits, underscores and dots (at least two segments, each starting with a letter, max 127 bytes); one invalid entry ignores the whole line.

- **`bridge_games`**: On the new engine, defaults to Arknights' official server only (`com.hypergryph.arknights`). On Classic, defaults to the 7 Onmyoji channel packages (`com.netease.onmyoji`, `com.netease.onmyoji.wyzymnqsd_cps`, `com.netease.onmyoji.bili`, `com.netease.onmyoji.huawei`, `com.netease.onmyoji.nearme.gamecenter`, `com.netease.onmyoji.vivo`, `com.tencent.tmgp.yys.zqb`) and Ruyuan CN (`com.lingxigames.yuan.cn`). **On Classic, removing them breaks startup for those games.** Classic delivers the list via `modavd.gate.on.<pkg>=1` and `modavd.gate.managed=1`.
- **`ndk_fast_sigsegv`**: Empty by default on the new engine. On Classic, defaults to `com.hypergryph.arknights` and `com.hypergryph.arknights.bilibili` (latter untested separately). Speeds up NEON/FP-heavy code (~8% faster Arknights load and ~15% lower CPU), but hangs apps that recover from SIGSEGV. Classic delivers the list via `modavd.ndk.nosigsegv.<pkg>=1`.
- **`ndk_direct_chain`**: Empty by default on the new engine. On Classic, defaults to `com.hypergryph.arknights` and `com.hypergryph.arknights.bilibili`. Rewrites exits in `ndk_translation 0.2.3` into direct jumps (~11–12% less CPU on Arknights home screen). Classic delivers the list via `modavd.chain=1`, `modavd.chain.stage=3` and `modavd.chain.target=<csv>` (91-byte property limit; master switch read at zygote start).

The new engine passes all three lists in the boot parameters `androidboot.modavd.bridge.*`, up to 1024 bytes each.

### DNS (`next_dns`)

The Windows new engine gives Android only the first of your computer's DNS servers. When that one does not answer, the next is not tried: no page opens in Android and it reports no internet.

- **`"auto"` or omitted**: checks your computer's DNS servers before each start. If all of them answer, nothing changes. If some do not, only the working ones are used. If none does, the fastest of `223.5.5.5`, `119.29.29.29`, `8.8.8.8` and `1.1.1.1` is used, and the names Android looks up are sent to it. If those do not answer either, the instance starts as usual. The emulator cannot use IPv6 servers starting with `fe80::`, so they count as not answering.
- **`"off"`**: no check. The emulator uses your computer's first DNS server.
- **Fixed addresses**: no check, the addresses are used as written. Separate several with commas, up to 4. Normally only the first is used:

```toml
[emulator]
next_dns = "8.8.8.8"
```

The manager log says which servers were used, and `summary.txt` in a problem report lists your computer's DNS servers and whether they work. After switching networks or turning a VPN on or off, restart the instance to check again. The check is sent by the manager, so it does not notice a firewall that blocks only the emulator.

### HTTPS connectivity probe (`captive_portal_https_url`)

- Windows new-engine Google Play instances: with the line left out or `"auto"`, and no URL in Android itself, a background check in the guest waits after every start for Android’s verdict on the network. If the stock probe passes, nothing changes. If it fails (Android reports limited connectivity, for example when the guest resolves `www.google.com` to an IPv6 address it cannot reach), the check sets Xiaomi’s `https://connect.rom.miui.com/generate_204` and reconnects the network once, so that start validates too. When its first check fails, Android stops joining `VirtWifi` by itself; the reconnect turns that back on, or the next start does. Auto-connect that you turned off in Android stays off. Android keeps the URL, and later starts use it at once. If Xiaomi’s probe fails as well (the host has no internet), the setting is removed again and the next start begins from the stock probe. Once switched, Xiaomi can see the probe request and source IP. The outcome is logged under the logcat tag `modavd-netprobe`. Other images are neither checked nor changed.

Only when Android reports limited connectivity and logs confirm the default HTTPS probe is unreachable, add a trusted public HTTPS endpoint returning HTTP `204` directly (no credentials, query or fragment) under `[guest]`:

```toml
[guest]
captive_portal_https_url = "https://probe.example.com/generate_204"
```

- HTTPS and certificate verification remain enabled; reconnect Android's network to apply. Image defaults may take precedence.
- A pinned URL turns the automatic check off. Setting the line back to `"auto"` does not clear a saved URL: to undo an override, first set the line to `"auto"`, then use that instance’s ADB shell to restore its previous value. If there was no previous value, use `settings delete global captive_portal_https_url`. Reconnect the Android network afterward.
- Manager logs and summaries redact the URL, though raw logcat/bugreports may contain it—inspect before sharing.

## Environment variables

Beyond the `modavd.toml` overrides above, common runtime environment variables include:

| Variable | Purpose |
| --- | --- |
| `MODAVD_ROOT` | Default ModAVD root folder (overridden by `--root`). |
| `MODAVD_LANG` | Overrides human-readable output language (`zh-CN` / `en`) for one process. |
| `MODAVD_UI_WINDOW` | On Windows, `edge` bypasses Wails and launches an Edge app window. |
| `MODAVD_DISABLE_VULKAN_OVERLAYS` | On Windows, `0` keeps OBS/RTSS/Steam Vulkan overlays enabled. |
| `MODAVD_PREVIEW_ENGINES` | Reserved toggle for engines marked `PreviewOnly` (none currently hidden). |
| `HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY` / `NO_PROXY` | Component downloads and automatic [update proxy](maintenance.md#update-proxy) selection use `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`. An explicit update proxy takes precedence. Per-app proxy `auto` detection checks `ALL_PROXY` first, then `HTTPS_PROXY` and `HTTP_PROXY`. |
