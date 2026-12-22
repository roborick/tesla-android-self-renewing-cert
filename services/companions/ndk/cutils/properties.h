// The three libcutils calls these programs use, on the public NDK property API,
// so they build without an Android source tree.
#pragma once
#include <string.h>
#include <sys/system_properties.h>
#define PROPERTY_KEY_MAX PROP_NAME_MAX
#define PROPERTY_VALUE_MAX PROP_VALUE_MAX

static inline int property_get(const char *key, char *value, const char *default_value) {
  int len = __system_property_get(key, value);
  if (len > 0) return len;
  if (default_value == NULL) return len;
  strncpy(value, default_value, PROPERTY_VALUE_MAX - 1);
  value[PROPERTY_VALUE_MAX - 1] = 0;
  return (int)strlen(value);
}
static inline int property_set(const char *key, const char *value) {
  return __system_property_set(key, value);
}
