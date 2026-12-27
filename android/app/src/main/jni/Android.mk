LOCAL_PATH := $(call my-dir)

include $(CLEAR_VARS)
LOCAL_MODULE := mangaresample
LOCAL_SRC_FILES := \
	manga_resample_jni.cpp \
	spatial_filter_core.cpp \
	color_lut_core.cpp \
	bubble_detector_core.cpp \
	bubble_micro_unet_core.cpp \
	bubble_detector_jni.cpp
LOCAL_CPPFLAGS := -std=c++17 -O3 -DNDEBUG -ffp-contract=off -Wall -Wextra -fvisibility=hidden -fno-exceptions -fno-rtti -ffunction-sections -fdata-sections
LOCAL_LDLIBS := -ljnigraphics -lm
LOCAL_LDFLAGS := -Wl,--gc-sections
ifeq ($(TARGET_ARCH_ABI),armeabi-v7a)
LOCAL_ARM_NEON := true
LOCAL_CPPFLAGS += -march=armv7-a -mfpu=neon -mfloat-abi=softfp
LOCAL_LDFLAGS += -Wl,-z,max-page-size=4096 -Wl,-z,common-page-size=4096
else
LOCAL_LDFLAGS += -Wl,-z,max-page-size=16384 -Wl,-z,common-page-size=16384
endif
include $(BUILD_SHARED_LIBRARY)
