#include <atomic>
#include <vector>
#include <string>
#include <mutex>
#include <thread>
#include <sstream>
#include <cstdlib>
#include <httplib.h>
#include <cJSON.h>
#include <cutils/properties.h>
#include <sys/types.h>
#include <sys/wait.h>
#include <unistd.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <dirent.h>
#include <sys/socket.h>
#include <netinet/in.h>
#include <arpa/inet.h>
#include <net/if.h>
#include <sys/ioctl.h>

const char *BAND_TYPE_SYSTEM_PROPERTY_KEY = "persist.tesla-android.softap.band_type";
const char *CHANNEL_SYSTEM_PROPERTY_KEY = "persist.tesla-android.softap.channel";
const char *CHANNEL_WIDTH_SYSTEM_PROPERTY_KEY = "persist.tesla-android.softap.channel_width";
const char *IS_ENABLED_SYSTEM_PROPERTY_KEY = "persist.tesla-android.softap.is_enabled";
const char *OFFLINE_MODE_IS_ENABLED_SYSTEM_PROPERTY_KEY = "persist.tesla-android.offline-mode.is_enabled";
const char *OFFLINE_MODE_TELEMETRY_IS_ENABLED_SYSTEM_PROPERTY_KEY = "persist.tesla-android.offline-mode.telemetry.is_enabled";
const char *OFFLINE_MODE_TESLA_FIRMWARE_DOWNLOADS_IS_ENABLED_SYSTEM_PROPERTY_KEY = "persist.tesla-android.offline-mode.tesla-firmware-downloads";
const char *VIRTUAL_DISPLAY_RESOLUTION_WIDTH_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.resolution.width";
const char *VIRTUAL_DISPLAY_RESOLUTION_HEIGHT_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.resolution.height";
const char *VIRTUAL_DISPLAY_DENSITY_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.density";
const char *VIRTUAL_DISPLAY_RESOLUTION_PRESET_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.resolutionPreset";
const char *VIRTUAL_DISPLAY_RENDERER_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.renderer";
const char *VIRTUAL_DISPLAY_IS_RESPONSIVE_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.is_responsive";
const char *VIRTUAL_DISPLAY_IS_H264_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.is_h264";
const char *VIRTUAL_DISPLAY_REFRESH_RATE_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.refresh_rate";
const char *VIRTUAL_DISPLAY_QUALITY_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.quality";
const char *VIRTUAL_DISPLAY_IS_REAR_DISPLAY_ENABLED_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.is-rear-display-enabled";
const char *VIRTUAL_DISPLAY_IS_REAR_DISPLAY_PRIORITISED_SYSTEM_PROPERTY_KEY = "persist.tesla-android.virtual-display.is-rear-display-prioritised";
const char *HEADLESS_CONFIG_IS_ENABLED_PROPERTY_KEY = "persist.drm_hwc.headless.is_enabled";
const char *HEADLESS_CONFIG_OVERRIDE_PROPERTY_KEY = "persist.drm_hwc.headless.config";
const char *HEADLESS_CONFIG_LATCH_PROPERTY_KEY = "persist.drm_hwc.latch";
const char *BROWSER_AUDIO_IS_ENABLED_SYSTEM_PROPERTY_KEY = "persist.tesla-android.browser_audio.is_enabled";
const char *BROWSER_AUDIO_VOLUME_SYSTEM_PROPERTY_KEY = "persist.tesla-android.browser_audio.volume";
const char *RELEASE_TYPE_SYSTEM_PROPERTY_KEY = "persist.tesla-android.releasetype";
const char *OTA_URL_SYSTEM_PROPERTY_KEY = "persist.tesla-android.updater.uri";
const char *GPS_IS_ENABLED_SYSTEM_PROPERTY_KEY = "persist.tesla-android.gps.is_active";
const char *GPS_HARDWARE_IS_DETECTED_SYSTEM_PROPERTY_KEY = "persist.tesla-android.gps_hw.is_detected";

static const int SERVICE_CHECK_INTERVAL_MS = 500;
static const int WIFI_SERVICE_TIMEOUT_SECONDS = 120;
static const int WINDOW_SERVICE_TIMEOUT_SECONDS = 60;
static const int SOFTAP_INTERFACE_POLL_INTERVAL_MS = 500;
static const int SOFTAP_INTERFACE_WAIT_SECONDS = 10;
static const int SOFTAP_RETRY_DELAY_SECONDS = 3;
static const int SOFTAP_START_TIMEOUT_AFTER_BOOT_SECONDS = 120;

int get_system_property_int(const char* prop_name) {
  char prop_value[PROPERTY_VALUE_MAX];
  if (property_get(prop_name, prop_value, nullptr) > 0) {
    return atoi(prop_value);
  } else {
    return -1;
  }
}

std::string get_system_property_string(const char* prop_name) {
  char prop_value[PROPERTY_VALUE_MAX];
  if (property_get(prop_name, prop_value, nullptr) > 0) {
    return prop_value;
  }
  return std::string();
}

// Thread local so the pointer stays valid for the whole request handler, which may
// run concurrently with the boot setup thread.
const char* get_system_property(const char* prop_name) {
  static thread_local char prop_value[PROPERTY_VALUE_MAX];
  if (property_get(prop_name, prop_value, nullptr) > 0) {
    return prop_value;
  } else {
    return nullptr;
  }
}

// Asks servicemanager for a service without blocking. `service check` is a tiny
// native binary (no JVM, unlike wm/cmd) and performs the same lookup a native
// checkService would, through the shell this service already spawns for its other
// commands. A denial looks exactly like an unregistered service, so callers must
// only wait while the lookups are proven to work (see service_lookups_work).
bool service_is_registered(const char* service_name) {
  std::string command = std::string("/system/bin/service check ") + service_name + " 2>/dev/null";

  FILE* pipe = popen(command.c_str(), "r");
  if (pipe == nullptr) {
    perror("popen failed");
    return true;
  }

  char line[256];
  bool reported = false;
  bool found = false;
  while (fgets(line, sizeof(line), pipe) != nullptr) {
    reported = true;
    if (strstr(line, ": found") != nullptr) {
      found = true;
    }
  }
  if (pclose(pipe) == -1) {
    perror("pclose failed");
  }

  // No usable answer: assume the service is there and let the command that needs
  // it fail on its own instead of waiting for nothing.
  return reported ? found : true;
}

// Policy is not required to let this service (init domain) look up any service at
// all. SurfaceFlinger is registered before we are started, so waiting only makes
// sense once that lookup has been answered; otherwise the pre-existing "just run
// the command" behaviour is kept. Re-probed until it succeeds so an early answer
// cannot disable waiting for the whole lifetime.
bool service_lookups_work() {
  static std::atomic_bool works(false);
  if (works.load(std::memory_order_relaxed)) {
    return true;
  }
  if (service_is_registered("SurfaceFlinger")) {
    works.store(true, std::memory_order_relaxed);
    return true;
  }
  return false;
}

// Returns false when the service never showed up. Callers still run their command
// in that case: the wait only keeps them from failing early, and a missing service
// makes those commands fail harmlessly on their own.
bool wait_for_service(const char* service_name, int timeout_seconds) {
  if (!service_lookups_work()) {
    fprintf(stderr, "Service lookups unavailable, continuing without waiting for %s\n", service_name);
    return true;
  }

  for (int waited_ms = 0; ; waited_ms += SERVICE_CHECK_INTERVAL_MS) {
    if (service_is_registered(service_name)) {
      return true;
    }
    if (waited_ms >= timeout_seconds * 1000) {
      fprintf(stderr, "Service %s still not registered after %d s, continuing anyway\n",
              service_name, timeout_seconds);
      return false;
    }
    usleep(SERVICE_CHECK_INTERVAL_MS * 1000);
  }
}

int is_usb_device_present(const char *vendor_id, const char *product_id) {
    const char *usb_devices_path = "/sys/bus/usb/devices/";
    DIR *dir;
    struct dirent *entry;

    dir = opendir(usb_devices_path);
    if (!dir) {
        perror("Could not open /sys/bus/usb/devices");
        return 0;
    }

    while ((entry = readdir(dir)) != NULL) {
        char vendor_file_path[256];
        char product_file_path[256];
        char vid[5], pid[5];

        snprintf(vendor_file_path, sizeof(vendor_file_path), "%s%s/idVendor", usb_devices_path, entry->d_name);
        snprintf(product_file_path, sizeof(product_file_path), "%s%s/idProduct", usb_devices_path, entry->d_name);

        FILE *vendor_file = fopen(vendor_file_path, "r");
        FILE *product_file = fopen(product_file_path, "r");

        if (!vendor_file || !product_file) {
            if (vendor_file) fclose(vendor_file);
            if (product_file) fclose(product_file);
            continue;
        }

        fgets(vid, sizeof(vid), vendor_file);
        fgets(pid, sizeof(pid), product_file);

        fclose(vendor_file);
        fclose(product_file);

        vid[strcspn(vid, "\n")] = 0;
        pid[strcspn(pid, "\n")] = 0;

        if (strcmp(vid, vendor_id) == 0 && strcmp(pid, product_id) == 0) {
            closedir(dir);
            return 1;
        }
    }

    closedir(dir);
    return 0;
}

int is_port_open(const char *ip, int port) {
    struct sockaddr_in address;
    int sockfd, status;
    struct timeval timeout;

    timeout.tv_sec = 1;
    timeout.tv_usec = 0;

    sockfd = socket(AF_INET, SOCK_STREAM, 0);
    if (sockfd < 0) {
        perror("Socket creation failed");
        return 0;
    }

    setsockopt(sockfd, SOL_SOCKET, SO_RCVTIMEO, (char *)&timeout, sizeof(timeout));
    setsockopt(sockfd, SOL_SOCKET, SO_SNDTIMEO, (char *)&timeout, sizeof(timeout));

    address.sin_family = AF_INET;
    address.sin_port = htons(port);
    inet_pton(AF_INET, ip, &address.sin_addr);

    status = connect(sockfd, (struct sockaddr *)&address, sizeof(address));
    close(sockfd);

    return status == 0;
}

int does_interface_exist(const char *interface_name) {
    int sockfd = socket(AF_INET, SOCK_DGRAM, 0);
    if (sockfd < 0) {
        perror("Socket creation failed");
        return 0;
    }

    struct ifreq ifr = {};
    strncpy(ifr.ifr_name, interface_name, IFNAMSIZ - 1);

    int result = ioctl(sockfd, SIOCGIFINDEX, &ifr);
    close(sockfd);

    return result != -1;
}

void handle_post_success(httplib::Response& res) {
  res.status = 200;
  res.set_content("OK", "text/plain");
}

void handle_preflight(httplib::Response& res) {
  res.set_header("Access-Control-Max-Age", "1728000");
  res.set_header("Content-Length", "0");
  res.set_header("Content-Type", "text/plain; charset=utf-8");
  res.status = 204;
}

void handle_error(httplib::Response& res) {
  res.status = 500;
  res.set_content("Internal Server Error", "text/plain");
}

void add_string_property(cJSON* json, const char* prop_name, const char* prop_value, httplib::Response& res) {
  if (prop_value == NULL) {
    handle_error(res);
    return;
  }
  cJSON_AddStringToObject(json, prop_name, prop_value);
}

void add_number_property(cJSON* json, const char* prop_name, int prop_value, httplib::Response& res) {
  cJSON_AddNumberToObject(json, prop_name, prop_value);
}

// Runs a binary and returns its exit code, or -1 when it could not be started.
// waitpid targets the child we forked because other threads may spawn children
// (system(), popen()) at the same time.
static int run_program(const char* path, const std::vector<const char*>& args) {
  pid_t pid = fork();
  if (pid == -1) {
    perror("fork failed");
    return -1;
  }
  if (pid == 0) {
    std::vector<char*> argv;
    argv.push_back(const_cast<char*>(path));
    for (const char* arg : args) {
      argv.push_back(const_cast<char*>(arg));
    }
    argv.push_back(nullptr);
    execv(path, argv.data());
    perror("execv failed");
    _exit(127);
  }

  int status;
  if (waitpid(pid, &status, 0) == -1) {
    perror("waitpid failed");
    return -1;
  }
  return WIFEXITED(status) ? WEXITSTATUS(status) : -1;
}

static const char* WM_BINARY = "/system/bin/wm";
static const char* RMMOD_BINARY = "/vendor/bin/rmmod";
static const char* MODPROBE_BINARY = "/vendor/bin/modprobe";

// Display configuration this process has applied successfully. wm overrides do
// not survive a reboot, so this is authoritative for the current boot and lets
// unchanged requests skip the (expensive) wm and module work entirely.
struct AppliedDisplayConfig {
  bool valid = false;
  int width = -1;
  int height = -1;
  int density = -1;
  int refresh_rate = -1;
};

// Everything below is reached from both the HTTP worker threads and the boot
// setup thread.
std::mutex display_config_mutex;
AppliedDisplayConfig applied_display_config;
bool size_reset_done = false;

// Called with display_config_mutex held.
static bool applied_config_matches(int width, int height, int density, int refreshRate) {
  const AppliedDisplayConfig& applied = applied_display_config;
  return applied.valid && applied.width == width && applied.height == height &&
         applied.density == density && applied.refresh_rate == refreshRate;
}

static bool display_config_changed(int width, int height, int density, int refreshRate) {
  std::lock_guard<std::mutex> lock(display_config_mutex);
  return !applied_config_matches(width, height, density, refreshRate);
}

void configure_virtual_display(int width, int height, int density, int refreshRate) {
  std::ostringstream resolutionStream, densityStream;
  resolutionStream << width << "x" << height << "@" << refreshRate;

  densityStream << density;

  const std::string resolutionStr = resolutionStream.str();
  const std::string densityStr = densityStream.str();

  // Repeated requests must not pay for the service check below.
  if (!display_config_changed(width, height, density, refreshRate)) {
    printf("Display config %s density %d already applied, nothing to do\n",
           resolutionStr.c_str(), density);
    return;
  }

  // POSTed configs may arrive while system_server is still coming up. This can take
  // a while, so it happens before the mutex is taken: holding it would leave the
  // request waiting and block every other display request behind it.
  wait_for_service("window", WINDOW_SERVICE_TIMEOUT_SECONDS);

  std::lock_guard<std::mutex> lock(display_config_mutex);

  // A concurrent request may have applied this config while we waited.
  if (applied_config_matches(width, height, density, refreshRate)) {
    printf("Display config %s density %d already applied, nothing to do\n",
           resolutionStr.c_str(), density);
    return;
  }

  const AppliedDisplayConfig& applied = applied_display_config;

  const bool resolution_changed = !applied.valid || applied.width != width || applied.height != height;
  const bool density_changed = !applied.valid || applied.density != density;

  if (!size_reset_done) {
    // Resolution is overridden through drm_hwc now; this only clears an
    // override left behind by releases that used wm for it.
    int status = run_program(WM_BINARY, {"size", "reset"});
    size_reset_done = true;
    if (status != 0) {
      fprintf(stderr, "wm size reset exited with %d\n", status);
    }
  }

  bool applied_cleanly = true;

  if (density_changed) {
    int status = run_program(WM_BINARY, {"density", densityStr.c_str()});
    if (status != 0) {
      fprintf(stderr, "wm density %s exited with %d\n", densityStr.c_str(), status);
      applied_cleanly = false;
    }
  }

  if (resolution_changed) {
    // The touch absolute limits are module parameters, so the module has to be
    // reloaded for a new resolution.
    run_program(RMMOD_BINARY, {"virtual_touchscreen"});

    std::ostringstream absXMaxStream, absYMaxStream;
    absXMaxStream << "abs_x_max_param=" << width;
    absYMaxStream << "abs_y_max_param=" << height;
    const std::string absXMaxParam = absXMaxStream.str();
    const std::string absYMaxParam = absYMaxStream.str();

    int status = run_program(MODPROBE_BINARY, {"-d", "/vendor/lib/modules", "-a", "virtual_touchscreen",
                                              absXMaxParam.c_str(), absYMaxParam.c_str()});
    if (status != 0) {
      fprintf(stderr, "loading virtual_touchscreen for %s exited with %d\n", resolutionStr.c_str(), status);
      applied_cleanly = false;
    }
  }

  std::string headlessOverrideValueStr = get_system_property_string(HEADLESS_CONFIG_OVERRIDE_PROPERTY_KEY);
  int isHeadless = get_system_property_int(HEADLESS_CONFIG_IS_ENABLED_PROPERTY_KEY);
  if (headlessOverrideValueStr == resolutionStr) {
    printf("Headless override config unchanged\n");
  } else if (isHeadless != 0) {
    printf("Headless override config %s -> %s, triggering the latch\n",
           headlessOverrideValueStr.c_str(), resolutionStr.c_str());
    system("stop tesla-android-virtual-display");
    property_set(HEADLESS_CONFIG_OVERRIDE_PROPERTY_KEY, resolutionStr.c_str());
    property_set(HEADLESS_CONFIG_LATCH_PROPERTY_KEY, "1");
    sleep(1);
    system("start tesla-android-virtual-display");
  } else {
    // drm_hwc sees a real monitor (or has not decided yet): writing the override
    // here would change the resolution of the next headless boot, so keep it as is.
    printf("Not in headless mode, headless override stays %s\n", headlessOverrideValueStr.c_str());
  }

  if (!applied_cleanly) {
    fprintf(stderr, "Display config %s density %d not fully applied, retrying on the next request\n",
            resolutionStr.c_str(), density);
    return;
  }

  applied_display_config = AppliedDisplayConfig{true, width, height, density, refreshRate};
}

int get_cpu_temperature() {
    FILE* file = fopen("/sys/class/thermal/thermal_zone0/temp", "r");
    if (file == NULL) {
        printf("Failed to open the file.\n");
        return -1;
    }

    int temperature;
    fscanf(file, "%d", &temperature);

    fclose(file);

    int temperatureCelsius = temperature / 1000;
    return temperatureCelsius;
}

char* get_serial_number() {
    uint32_t serial = 0;
    static char serialStr[17];

    FILE *fp = fopen("/sys/firmware/devicetree/base/serial-number", "r");

    if (fp == NULL) {
        perror("/sys/firmware/devicetree/base/serial-number");
        return const_cast<char*>("unknown");
    }

    if (fscanf(fp, "%x", &serial) != 1) {
        perror("Failed to read serial number");
        fclose(fp);
        return const_cast<char*>("unknown");
    }

    fclose(fp);

    snprintf(serialStr, sizeof(serialStr), "%08x", serial);
    return serialStr;
}

enum class SoftApProbe { UP, DOWN, UNKNOWN };

// `iw dev` lists one block per interface; an access point shows a "type AP" line.
static SoftApProbe softap_probe_with_iw() {
  FILE* pipe = popen("iw dev 2>/dev/null", "r");
  if (pipe == nullptr) {
    perror("popen failed");
    return SoftApProbe::UNKNOWN;
  }

  char line[256];
  bool found = false;
  while (fgets(line, sizeof(line), pipe) != nullptr) {
    if (strstr(line, "type AP") != nullptr) {
      found = true;
    }
  }

  // A failing iw (not installed, not permitted by the policy of this domain) says
  // nothing about the hotspot, so it is not an answer. No output with a successful
  // exit really means "no wireless interface yet".
  int status = pclose(pipe);
  return status != 0 ? SoftApProbe::UNKNOWN : (found ? SoftApProbe::UP : SoftApProbe::DOWN);
}

// Layout of struct iwreq for the read-only mode query: the interface name followed
// by the 16-byte iwreq_data union, whose first member is the mode. The kernel copies
// the whole struct in and back out, so the union must keep its full size.
struct iwreq_mode {
  char name[IFNAMSIZ];
  union {
    unsigned int mode;
    unsigned char raw[16];
  } u;
};
static_assert(sizeof(iwreq_mode) == 32, "must match sizeof(struct iwreq)");

static const unsigned long SIOCGIWMODE_REQUEST = 0x8B07;
static const unsigned int IW_MODE_MASTER = 3;

// Second source of truth for when iw cannot be run from this domain: the wireless
// extensions mode of every interface, asked with an ioctl on a socket this service
// already uses for its other interface queries. UNKNOWN when no interface answered,
// which is the case when the kernel has no wireless extensions compatibility.
static SoftApProbe softap_probe_with_interface_modes() {
  int sockfd = socket(AF_INET, SOCK_DGRAM, 0);
  if (sockfd < 0) {
    perror("Socket creation failed");
    return SoftApProbe::UNKNOWN;
  }

  DIR* dir = opendir("/sys/class/net");
  if (dir == nullptr) {
    perror("Could not open /sys/class/net");
    close(sockfd);
    return SoftApProbe::UNKNOWN;
  }

  SoftApProbe probe = SoftApProbe::UNKNOWN;
  struct dirent* entry;
  while ((entry = readdir(dir)) != nullptr) {
    if (strcmp(entry->d_name, "lo") == 0) {
      continue;
    }

    iwreq_mode request;
    memset(&request, 0, sizeof(request));
    strncpy(request.name, entry->d_name, sizeof(request.name) - 1);

    // Fails for anything that is not a wireless interface, and for every interface
    // when the kernel has no wireless extensions compatibility.
    if (ioctl(sockfd, SIOCGIWMODE_REQUEST, &request) != 0) {
      continue;
    }

    probe = request.u.mode == IW_MODE_MASTER ? SoftApProbe::UP : SoftApProbe::DOWN;
    if (probe == SoftApProbe::UP) {
      break;
    }
  }

  closedir(dir);
  close(sockfd);
  return probe;
}

bool softap_interface_exists() {
  SoftApProbe probe = softap_probe_with_iw();
  if (probe == SoftApProbe::UNKNOWN) {
    probe = softap_probe_with_interface_modes();
    if (probe != SoftApProbe::UNKNOWN) {
      printf("Softap %s according to the interface modes, iw is unusable\n",
             probe == SoftApProbe::UP ? "is up" : "is down");
    }
  }

  if (probe == SoftApProbe::UNKNOWN) {
    // Neither source can be used: assume the hotspot is up rather than restarting
    // it and kicking the clients that already connected.
    fprintf(stderr, "Softap state could not be determined, assuming it is up\n");
    return true;
  }
  return probe == SoftApProbe::UP;
}

bool wait_for_softap_interface(int timeout_seconds) {
  for (int waited_ms = 0; waited_ms <= timeout_seconds * 1000;
       waited_ms += SOFTAP_INTERFACE_POLL_INTERVAL_MS) {
    if (softap_interface_exists()) {
      return true;
    }
    usleep(SOFTAP_INTERFACE_POLL_INTERVAL_MS * 1000);
  }
  return false;
}

// Set when the hotspot is asked to stop while the boot-time start retries are
// still running, so those retries cannot switch it back on.
std::atomic_bool softap_stop_requested(false);

void start_softap() { 
  system("iw reg set PH");
  sleep(1);
  system("cmd wifi start-softap-with-existing-config");
}

void stop_softap() {
  softap_stop_requested.store(true);
  system("cmd wifi stop-softap");
}

// True once the hotspot has been switched off during this boot: through
// stop_softap, or by /api/softApState turning the persisted setting off. A setting
// that was already off before the boot-time start began does not count, because the
// hotspot is started regardless of it by design.
bool softap_disabled_since_start(bool setting_off_at_start) {
  if (softap_stop_requested.load()) {
    return true;
  }
  return !setting_off_at_start && get_system_property_int(IS_ENABLED_SYSTEM_PROPERTY_KEY) == 0;
}

void start_softap_if_enabled() {
  //if(get_system_property_int(IS_ENABLED_SYSTEM_PROPERTY_KEY) == 1) {
    const bool setting_off_at_start = get_system_property_int(IS_ENABLED_SYSTEM_PROPERTY_KEY) == 0;

    wait_for_service("wifi", WIFI_SERVICE_TIMEOUT_SECONDS);

    // The wifi service can be registered before WifiService accepts commands, so a
    // single start request can be dropped without a visible error. Retry until an
    // AP interface really exists, and never once one does: restarting would kick
    // the clients that already connected.
    int retry_budget_seconds = 0;
    while (true) {
      // The hotspot may have been switched off while these retries run.
      if (softap_disabled_since_start(setting_off_at_start)) {
        printf("Softap was disabled, not starting it\n");
        return;
      }

      start_softap();
      if (wait_for_softap_interface(SOFTAP_INTERFACE_WAIT_SECONDS)) {
        printf("Softap interface is up\n");
        return;
      }

      sleep(SOFTAP_RETRY_DELAY_SECONDS);

      // The interface may still have come up during the pause: starting again
      // would disconnect whoever is already on it.
      if (softap_interface_exists()) {
        printf("Softap interface is up\n");
        return;
      }

      char boot_completed[PROPERTY_VALUE_MAX];
      property_get("sys.boot_completed", boot_completed, "0");
      if (strcmp(boot_completed, "1") != 0) {
        continue;
      }

      // Slightly underestimates a round, because the region-code command inside
      // start_softap also waits, so we never give up too early.
      retry_budget_seconds += SOFTAP_INTERFACE_WAIT_SECONDS + SOFTAP_RETRY_DELAY_SECONDS;
      if (retry_budget_seconds >= SOFTAP_START_TIMEOUT_AFTER_BOOT_SECONDS) {
        fprintf(stderr, "Softap interface never appeared, giving up about %d s after boot completed\n",
                SOFTAP_START_TIMEOUT_AFTER_BOOT_SECONDS);
        return;
      }
    }
  //}
}

void set_initial_display_resolution() {
  int width = get_system_property_int(VIRTUAL_DISPLAY_RESOLUTION_WIDTH_SYSTEM_PROPERTY_KEY);
  int height = get_system_property_int(VIRTUAL_DISPLAY_RESOLUTION_HEIGHT_SYSTEM_PROPERTY_KEY);
  int density = get_system_property_int(VIRTUAL_DISPLAY_DENSITY_SYSTEM_PROPERTY_KEY);
  int refresh_rate = get_system_property_int(VIRTUAL_DISPLAY_REFRESH_RATE_SYSTEM_PROPERTY_KEY);
  configure_virtual_display(width, height, density, refresh_rate);
}

// Slow one-time setup, kept off the thread that serves the REST API. The hotspot
// and the display configuration wait for unrelated services, so they do not run
// one after the other.
void run_boot_setup() {
  std::thread(set_initial_display_resolution).detach();
  start_softap_if_enabled();
}

int main() {
  httplib::Server server;
  // /api must answer before the hotspot and display setup finished.
  std::thread(run_boot_setup).detach();

  server.Get("/api/openUpdater", [](const httplib::Request& req, httplib::Response& res) {
    system("am start -a android.settings.SYSTEM_UPDATE_SETTINGS");
    res.status = 200;
  });

  server.Options("/api/openUpdater", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Get("/api/deviceInfo", [](const httplib::Request& req, httplib::Response& res) {
    cJSON* json = cJSON_CreateObject();

    int modem_status = (is_port_open("192.168.1.1", 80) || is_port_open("192.168.8.1", 80)) && (does_interface_exist("eth1") || does_interface_exist("eth2"));
    int carplay_status = is_usb_device_present("1314", "1520") || is_usb_device_present("1314", "1521");

    add_number_property(json, "cpu_temperature", get_cpu_temperature(), res);
    add_string_property(json, "serial_number", get_serial_number(), res);
    add_string_property(json, "device_model", get_system_property("ro.product.model"), res);
    add_number_property(json, "is_modem_detected", modem_status, res);
    add_number_property(json, "is_carplay_detected", carplay_status, res);
    add_string_property(json, "release_type", get_system_property(RELEASE_TYPE_SYSTEM_PROPERTY_KEY), res);
    add_string_property(json, "ota_url", get_system_property(OTA_URL_SYSTEM_PROPERTY_KEY), res);

    char* json_str = cJSON_Print(json);

    res.set_header("Content-Type", "application/json");
    res.set_content(json_str, "application/json");
    res.status = 200;

    cJSON_Delete(json);
    free(json_str);
  });

  server.Options("/api/deviceInfo", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Get("/api/health", [](const httplib::Request& req, httplib::Response& res) {
    res.status = 200;
  });

  server.Options("/api/health", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Get("/api/configuration", [](const httplib::Request& req, httplib::Response& res) {
    cJSON* json = cJSON_CreateObject();

    add_number_property(json, BAND_TYPE_SYSTEM_PROPERTY_KEY, get_system_property_int(BAND_TYPE_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, CHANNEL_SYSTEM_PROPERTY_KEY, get_system_property_int(CHANNEL_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, CHANNEL_WIDTH_SYSTEM_PROPERTY_KEY, get_system_property_int(CHANNEL_WIDTH_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, IS_ENABLED_SYSTEM_PROPERTY_KEY, get_system_property_int(IS_ENABLED_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, OFFLINE_MODE_IS_ENABLED_SYSTEM_PROPERTY_KEY, get_system_property_int(OFFLINE_MODE_IS_ENABLED_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, OFFLINE_MODE_TELEMETRY_IS_ENABLED_SYSTEM_PROPERTY_KEY, get_system_property_int(OFFLINE_MODE_TELEMETRY_IS_ENABLED_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, OFFLINE_MODE_TESLA_FIRMWARE_DOWNLOADS_IS_ENABLED_SYSTEM_PROPERTY_KEY, get_system_property_int(OFFLINE_MODE_TESLA_FIRMWARE_DOWNLOADS_IS_ENABLED_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, BROWSER_AUDIO_IS_ENABLED_SYSTEM_PROPERTY_KEY, get_system_property_int(BROWSER_AUDIO_IS_ENABLED_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, BROWSER_AUDIO_VOLUME_SYSTEM_PROPERTY_KEY, get_system_property_int(BROWSER_AUDIO_VOLUME_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, GPS_IS_ENABLED_SYSTEM_PROPERTY_KEY, get_system_property_int(GPS_IS_ENABLED_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, GPS_HARDWARE_IS_DETECTED_SYSTEM_PROPERTY_KEY, get_system_property_int(GPS_HARDWARE_IS_DETECTED_SYSTEM_PROPERTY_KEY), res);

    char* json_str = cJSON_Print(json);

    res.set_header("Content-Type", "application/json");
    res.set_content(json_str, "application/json");
    res.status = 200;

    cJSON_Delete(json);
    free(json_str);
  });

  server.Options("/api/configuration", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/overrideReleaseType", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(RELEASE_TYPE_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/overrideReleaseType", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/overrideOtaUrl", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(OTA_URL_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/overrideOtaUrl", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/gpsState", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(GPS_IS_ENABLED_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/gpsState", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/browserAudioState", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(BROWSER_AUDIO_IS_ENABLED_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/browserAudioState", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/browserAudioVolume", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(BROWSER_AUDIO_VOLUME_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/browserAudioVolume", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/softApBand", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(BAND_TYPE_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/softApBand", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/softApChannel", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(CHANNEL_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/softApChannel", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/softApChannelWidth", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(CHANNEL_WIDTH_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/softApChannelWidth", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/softApState", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(IS_ENABLED_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        if (new_value[0] == '0') {
          softap_stop_requested.store(true);
        }
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/softApState", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/offlineModeState", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(OFFLINE_MODE_IS_ENABLED_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/offlineModeState", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/offlineModeTelemetryState", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(OFFLINE_MODE_TELEMETRY_IS_ENABLED_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/offlineModeTelemetryState", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.Post("/api/offlineModeTeslaFirmwareDownloads", [](const httplib::Request& req, httplib::Response& res) {
    const char* new_value = req.body.c_str();
    int result = property_set(OFFLINE_MODE_TESLA_FIRMWARE_DOWNLOADS_IS_ENABLED_SYSTEM_PROPERTY_KEY, new_value);
    if (result == 0) {
        handle_post_success(res);
    } else {
        handle_error(res);
    }
  });

  server.Options("/api/offlineModeTeslaFirmwareDownloads", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
   });

  server.Get("/api/displayState", [](const httplib::Request& req, httplib::Response& res) {
    cJSON* json = cJSON_CreateObject();

    add_number_property(json, "width", get_system_property_int(VIRTUAL_DISPLAY_RESOLUTION_WIDTH_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, "height", get_system_property_int(VIRTUAL_DISPLAY_RESOLUTION_HEIGHT_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, "density", get_system_property_int(VIRTUAL_DISPLAY_DENSITY_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, "refreshRate", get_system_property_int(VIRTUAL_DISPLAY_REFRESH_RATE_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, "quality", get_system_property_int(VIRTUAL_DISPLAY_QUALITY_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, "resolutionPreset", get_system_property_int(VIRTUAL_DISPLAY_RESOLUTION_PRESET_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, "renderer", get_system_property_int(VIRTUAL_DISPLAY_RENDERER_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, "isResponsive", get_system_property_int(VIRTUAL_DISPLAY_IS_RESPONSIVE_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, "isH264", get_system_property_int(VIRTUAL_DISPLAY_IS_H264_SYSTEM_PROPERTY_KEY), res);
    add_number_property(json, "isHeadless", get_system_property_int(HEADLESS_CONFIG_IS_ENABLED_PROPERTY_KEY), res);
    add_number_property(json, "isRearDisplayEnabled", get_system_property_int(VIRTUAL_DISPLAY_IS_REAR_DISPLAY_ENABLED_SYSTEM_PROPERTY_KEY), res);
	add_number_property(json, "isRearDisplayPrioritised", get_system_property_int(VIRTUAL_DISPLAY_IS_REAR_DISPLAY_PRIORITISED_SYSTEM_PROPERTY_KEY), res);

    char* json_str = cJSON_Print(json);

    res.set_header("Content-Type", "application/json");
    res.set_content(json_str, "application/json");
    res.status = 200;

    cJSON_Delete(json);
    free(json_str);
  });

  server.Post("/api/displayState", [](const httplib::Request& req, httplib::Response& res) {
    cJSON* json = cJSON_Parse(req.body.c_str());

    if (json == nullptr) {
        const char* error_ptr = cJSON_GetErrorPtr();
        if (error_ptr != nullptr) {
            fprintf(stderr, "Error before: %s\n", error_ptr);
        }
        handle_error(res);
        return;
    }

    cJSON* width = cJSON_GetObjectItemCaseSensitive(json, "width");
    cJSON* height = cJSON_GetObjectItemCaseSensitive(json, "height");
    cJSON* density = cJSON_GetObjectItemCaseSensitive(json, "density");
    cJSON* resolutionPreset = cJSON_GetObjectItemCaseSensitive(json, "resolutionPreset");
    cJSON* renderer = cJSON_GetObjectItemCaseSensitive(json, "renderer");
    cJSON* isResponsive = cJSON_GetObjectItemCaseSensitive(json, "isResponsive");
    cJSON* isH264 = cJSON_GetObjectItemCaseSensitive(json, "isH264");
    cJSON* refreshRate = cJSON_GetObjectItemCaseSensitive(json, "refreshRate");
    cJSON* quality = cJSON_GetObjectItemCaseSensitive(json, "quality");
    cJSON* isRearDisplayEnabled = cJSON_GetObjectItemCaseSensitive(json, "isRearDisplayEnabled");
    cJSON* isRearDisplayPrioritised = cJSON_GetObjectItemCaseSensitive(json, "isRearDisplayPrioritised");

    if (!cJSON_IsNumber(width) || !cJSON_IsNumber(height) || !cJSON_IsNumber(density) || !cJSON_IsNumber(resolutionPreset) || !cJSON_IsNumber(renderer) || !cJSON_IsNumber(isResponsive) || !cJSON_IsNumber(isH264) || !cJSON_IsNumber(refreshRate) || !cJSON_IsNumber(quality) || !cJSON_IsNumber(isRearDisplayEnabled) || !cJSON_IsNumber(isRearDisplayPrioritised)) {
        handle_error(res);
        cJSON_Delete(json);
        return;
    }

    int widthSetPropertyResult = property_set(VIRTUAL_DISPLAY_RESOLUTION_WIDTH_SYSTEM_PROPERTY_KEY, std::to_string(width->valueint).c_str());
    int heightSetPropertyResult = property_set(VIRTUAL_DISPLAY_RESOLUTION_HEIGHT_SYSTEM_PROPERTY_KEY, std::to_string(height->valueint).c_str());
    int densitySetPropertyResult = property_set(VIRTUAL_DISPLAY_DENSITY_SYSTEM_PROPERTY_KEY, std::to_string(density->valueint).c_str());
    int resolutionPresetSetPropertyResult = property_set(VIRTUAL_DISPLAY_RESOLUTION_PRESET_SYSTEM_PROPERTY_KEY, std::to_string(resolutionPreset->valueint).c_str());
    int rendererSetPropertyResult = property_set(VIRTUAL_DISPLAY_RENDERER_SYSTEM_PROPERTY_KEY, std::to_string(renderer->valueint).c_str());
    int isResponsiveSetPropertyResult = property_set(VIRTUAL_DISPLAY_IS_RESPONSIVE_SYSTEM_PROPERTY_KEY, std::to_string(isResponsive->valueint).c_str());
    int isH264SetPropertyResult = property_set(VIRTUAL_DISPLAY_IS_H264_SYSTEM_PROPERTY_KEY, std::to_string(isH264->valueint).c_str());
    int refreshRateSetPropertyResult = property_set(VIRTUAL_DISPLAY_REFRESH_RATE_SYSTEM_PROPERTY_KEY, std::to_string(refreshRate->valueint).c_str());
    int qualitySetPropertyResult = property_set(VIRTUAL_DISPLAY_QUALITY_SYSTEM_PROPERTY_KEY, std::to_string(quality->valueint).c_str());
    int isRearDisplayEnabledSetPropertyResult = property_set(VIRTUAL_DISPLAY_IS_REAR_DISPLAY_ENABLED_SYSTEM_PROPERTY_KEY, std::to_string(isRearDisplayEnabled->valueint).c_str());
    int isRearDisplayPrioritisedSetPropertyResult = property_set(VIRTUAL_DISPLAY_IS_REAR_DISPLAY_PRIORITISED_SYSTEM_PROPERTY_KEY, std::to_string(isRearDisplayPrioritised->valueint).c_str());

    if (widthSetPropertyResult == 0 && heightSetPropertyResult == 0 && densitySetPropertyResult == 0 && resolutionPresetSetPropertyResult == 0 && rendererSetPropertyResult == 0 && isResponsiveSetPropertyResult == 0 && isH264SetPropertyResult == 0 && refreshRateSetPropertyResult == 0 && qualitySetPropertyResult == 0 && isRearDisplayEnabledSetPropertyResult == 0 && isRearDisplayPrioritisedSetPropertyResult == 0) {
        handle_post_success(res);
        configure_virtual_display(width->valueint, height->valueint, density->valueint, refreshRate->valueint);
    } else {
        handle_error(res);
    }

    cJSON_Delete(json);
  });

  server.Options("/api/displayState", [](const httplib::Request& req, httplib::Response& res) {
    handle_preflight(res);
  });

  server.set_post_routing_handler([](const auto& req, auto& res) {
    res.set_header("Allow", "GET, POST, HEAD, OPTIONS");
  });

  // Only lighttpd may reach this API. It proxies /api and rejects other sites' pages.
  server.listen("127.0.0.1", 8081);
  return 0;
}
