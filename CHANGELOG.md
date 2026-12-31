# Changelog

## v1.0.0 — 2026-12-31

প্রথম রিলিজ।

- Telegram MTProto (user client, gotd) দিয়ে ফোন নাম্বার → কোড → (২FA থাকলে পাসওয়ার্ড) লগইন।
- লগইন করলেই Telegram-এ প্রাইভেট ভল্ট চ্যানেল (`MTBackup Vault`) স্বয়ংক্রিয়ভাবে তৈরি হয়; চাইলে Saved Messages মোড।
- Android (APK, arm64-v8a), Windows (amd64) ও Intel MacBook (macOS amd64) — তিন প্ল্যাটফর্মের জন্য একই ইঞ্জিন ও ওয়েব ড্যাশবোর্ড।
- নতুন ও পরিবর্তিত ফাইল স্বয়ংক্রিয়ভাবে ব্যাকআপ (ডিফল্ট প্রতি ১৫ মিনিটে), ম্যানুয়াল “এখনই ব্যাকআপ করুন” বোতাম।
- `Android/data`, `Android/obb`, `.thumbnails`, `.trashed`, লুকানো ফাইল ইত্যাদি বাদ দেওয়ার নিয়ম; সর্বোচ্চ ফাইল সাইজ ১৯০০ MB (পরিবর্তনযোগ্য)।
- প্রতিটি ফাইলের ক্যাপশনে ডিভাইস ও রিমোট পাথ; `mtbackup-manifest-<device>.json` ম্যানিফেস্ট।
- অ্যাপের ভেতরে ও রিলিজ ট্যাগ/টাইটেল/নোটে ভার্সন (`v1.0.0`), APK-এর `versionName`/`versionCode`।
- GitHub Actions দিয়ে স্বয়ংক্রিয় বিল্ড, যাচাই ও GitHub Release-এ APK + Windows EXE + macOS বাইনারি প্রকাশ।
