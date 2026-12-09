#include <SPI.h>
#include <DHT.h>
#include <MFRC522.h>

// SHARED_SECRET lives in secret.h (not in git). Copy secret.h.example to
// secret.h next to this file and put the same value in SMARTHOME_SIG_KEY on
// the Raspberry Pi (mise.local.toml). It signs telemetry (Arduino -> Pi) and
// commands (Pi -> Arduino).
#include "secret.h"

#define GAS_PIN      A0
#define RELAY_PIN    A1
#define DHT_PIN      A4
#define PIR_PIN      A3
#define DHT_TYPE     DHT11

const byte DIRECT_SS  = 53;
const byte DIRECT_RST = 5;
const byte SHIELD_SS  = 48;
const byte SHIELD_RST = 49;

#define RELAY_ON  LOW
#define RELAY_OFF HIGH

const unsigned long TELEMETRY_INTERVAL_MS = 250;
const unsigned long RFID_COOLDOWN_MS = 3000;
const unsigned long GAS_EVENT_COOLDOWN_MS = 10000;
const int GAS_EMERGENCY_RAW = 100;
const byte GAS_CONFIRMATIONS = 3;
// A command must carry n = a telemetry seq from the last 40 frames (~10 s).
const uint32_t COMMAND_MAX_AGE = 40;

DHT dht(DHT_PIN, DHT_TYPE);
MFRC522 directReader(DIRECT_SS, DIRECT_RST);
MFRC522 shieldReader(SHIELD_SS, SHIELD_RST);
MFRC522* reader = nullptr;

byte activeSS = 0;
byte activeRST = 0;
byte activeVersion = 0;
uint32_t telemetrySeq = 0;

bool relayUnlocked = false;
bool lockdown = false;
unsigned long unlockUntil = 0;
unsigned long lastTelemetry = 0;
unsigned long rfidCooldownUntil = 0;
unsigned long lastGasEvent = 0;
byte gasLowCount = 0;
bool commandSeen = false;
uint32_t lastCommandN = 0;

int latestGas = 0;
int latestPir = 0;
float latestTemperature = NAN;
float latestHumidity = NAN;
String latestRfid = "NONE";
String lastTrigger = "INIT";

// One line buffer per port. "discard" skips the rest of a line that was too
// long, so its tail is never glued to the next command. "ready" holds a
// complete line until loop() runs it.
struct LineBuffer {
  const char* port;
  char text[128];
  byte length;
  bool discard;
  bool ready;
  bool dropped; // a too-long line was thrown away: report it
};

LineBuffer serial1Line = {"Serial1", {0}, 0, false, false, false};
LineBuffer usbLine = {"USB", {0}, 0, false, false, false};
const char* commandPort = "";

void pumpSerial();
void writeLine(HardwareSerial& port, const String& text);

bool validReaderVersion(byte version) {
  // 0xB2 is the RC522-compatible clone in the OSOYOO reader.
  return version == 0x88 || version == 0x90 || version == 0x91 ||
         version == 0x92 || version == 0xB2;
}

void prepareRfidPins() {
  pinMode(DIRECT_SS, OUTPUT);
  pinMode(SHIELD_SS, OUTPUT);
  digitalWrite(DIRECT_SS, HIGH);
  digitalWrite(SHIELD_SS, HIGH);

  pinMode(DIRECT_RST, OUTPUT);
  pinMode(SHIELD_RST, OUTPUT);
  digitalWrite(DIRECT_RST, HIGH);
  digitalWrite(SHIELD_RST, HIGH);
}

byte readReaderVersion(MFRC522& candidate, byte ss, byte rst) {
  digitalWrite(DIRECT_SS, HIGH);
  digitalWrite(SHIELD_SS, HIGH);
  digitalWrite(rst, HIGH);
  digitalWrite(ss, LOW);
  candidate.PCD_Init();
  delay(50);
  byte version = candidate.PCD_ReadRegister(MFRC522::VersionReg);
  digitalWrite(ss, HIGH);
  return version;
}

void initializeRfid() {
  byte directVersion = readReaderVersion(
    directReader, DIRECT_SS, DIRECT_RST
  );
  byte shieldVersion = readReaderVersion(
    shieldReader, SHIELD_SS, SHIELD_RST
  );

  if (validReaderVersion(directVersion)) {
    reader = &directReader;
    activeSS = DIRECT_SS;
    activeRST = DIRECT_RST;
    activeVersion = directVersion;
    reader->PCD_Init();
    Serial.println(F("RFID VALID: direct Mega wiring SS=53 RST=5"));
  } else if (validReaderVersion(shieldVersion)) {
    reader = &shieldReader;
    activeSS = SHIELD_SS;
    activeRST = SHIELD_RST;
    activeVersion = shieldVersion;
    reader->PCD_Init();
    Serial.println(F("RFID VALID: OSOYOO shield wiring SS=48 RST=49"));
  } else {
    Serial.println(F("RFID ERROR: no valid reader response"));
  }
}

uint16_t fnv16Update(uint16_t value, byte data) {
  value ^= data;
  return (uint16_t)(value * 0x0101);
}

uint16_t keyedSignature(const char* body, size_t length) {
  uint16_t value = 0x811C;
  for (const char* p = SHARED_SECRET; *p; p++) {
    value = fnv16Update(value, (byte)*p);
  }
  value = fnv16Update(value, '|');
  for (size_t i = 0; i < length; i++) {
    value = fnv16Update(value, (byte)body[i]);
  }
  return value;
}

uint16_t keyedSignature(const String& body) {
  return keyedSignature(body.c_str(), body.length());
}

String floatText(float value) {
  if (isnan(value)) return "null";
  return String(value, 1);
}

void sendTelemetry() {
  uint32_t seq = ++telemetrySeq;
  String temperature = floatText(latestTemperature);
  String humidity = floatText(latestHumidity);
  String body = String(seq) + "|" + String(latestPir) + "|" +
                temperature + "|" + humidity + "|" + String(latestGas) +
                "|" + latestRfid + "|" + String(relayUnlocked ? 1 : 0) +
                "|" + lastTrigger + "|" + String(lockdown ? 1 : 0);
  uint16_t signature = keyedSignature(body);

  String line = F("{\"seq\":");
  line += seq;
  line += F(",\"pir\":");
  line += latestPir;
  line += F(",\"t\":");
  line += temperature;
  line += F(",\"h\":");
  line += humidity;
  line += F(",\"gas\":");
  line += latestGas;
  line += F(",\"rfid\":\"");
  line += latestRfid;
  line += F("\",\"relay\":");
  line += relayUnlocked ? 1 : 0;
  line += F(",\"trigger\":\"");
  line += lastTrigger;
  line += F("\",\"lockdown\":");
  line += lockdown ? 1 : 0;
  line += F(",\"sig\":\"");
  const char* digits = "0123456789abcdef";
  line += digits[(signature >> 12) & 0x0F];
  line += digits[(signature >> 8) & 0x0F];
  line += digits[(signature >> 4) & 0x0F];
  line += digits[signature & 0x0F];
  line += F("\"}");

  writeLine(Serial1, line);
  writeLine(Serial, line);
}

void unlockFor(unsigned long milliseconds, const char* trigger) {
  // No exception, gas included: a gas sensor anyone can reach from outside
  // must not be a way through the lockdown.
  if (lockdown) {
    Serial.println(F("UNLOCK rejected: lockdown is active"));
    lastTrigger = "LOCKDOWN_REJECT";
    sendTelemetry();
    return;
  }

  relayUnlocked = true;
  digitalWrite(RELAY_PIN, RELAY_ON);
  lastTrigger = trigger;
  unlockUntil = millis() + milliseconds;
  // Debug text first, telemetry last: the Pi reacts to the frame at once and
  // nothing slow may run while its next command arrives.
  Serial.print(F("RELAY physical state=UNLOCKED trigger="));
  Serial.println(trigger);
  sendTelemetry();
}

void lockNow(const char* trigger) {
  relayUnlocked = false;
  digitalWrite(RELAY_PIN, RELAY_OFF);
  unlockUntil = 0;
  lastTrigger = trigger;
  Serial.print(F("RELAY physical state=LOCKED trigger="));
  Serial.println(trigger);
  sendTelemetry();
}

bool hasCommand(const char* line, const char* command) {
  String expected = String("\"cmd\":\"") + command + "\"";
  return String(line).indexOf(expected) >= 0;
}

long jsonNumber(const char* line, const char* key, long fallback) {
  String text(line);
  String marker = String("\"") + key + "\":";
  int start = text.indexOf(marker);
  if (start < 0) return fallback;
  start += marker.length();
  return text.substring(start).toInt();
}

// A command is exactly one JSON object: it starts with '{', ends with '}' and
// has no other braces. If the 64-byte serial buffer overflows, the cut-off
// start of one command gets glued to the next one (on the real board a
// LOCKDOWN 1 was executed as an UNLOCK this way); such lines are rejected.
bool wellFormedCommand(const char* line) {
  size_t n = strlen(line);
  if (n < 2 || line[0] != '{' || line[n - 1] != '}') return false;
  for (size_t i = 1; i < n - 1; i++) {
    if (line[i] == '{' || line[i] == '}') return false;
  }
  return true;
}

int hexValue(char c) {
  if (c >= '0' && c <= '9') return c - '0';
  if (c >= 'a' && c <= 'f') return c - 'a' + 10;
  return -1;
}

// Commands from the Pi end with ,"sig":"xxxx"} where xxxx is keyedSignature()
// of every byte before ,"sig":" — so a command with a lost or changed byte,
// or one written by someone without the secret, is never executed.
// "n" is the last telemetry seq the Pi saw: it must be recent and greater
// than the n of the previous command, so a recorded command cannot be
// replayed later.
bool authenticCommand(const char* line) {
  const char* marker = strstr(line, ",\"sig\":\"");
  if (marker == nullptr) return false;
  const char* hex = marker + 8; // after ,"sig":"
  if (strlen(hex) != 6 || hex[4] != '"' || hex[5] != '}') return false;

  uint16_t received = 0;
  for (byte i = 0; i < 4; i++) {
    int digit = hexValue(hex[i]);
    if (digit < 0) return false;
    received = (received << 4) | digit;
  }
  if (keyedSignature(line, marker - line) != received) return false;

  long n = jsonNumber(line, "n", -1);
  if (n <= 0) return false;
  uint32_t un = (uint32_t)n;
  if (un > telemetrySeq || telemetrySeq - un > COMMAND_MAX_AGE) return false;
  if (commandSeen && un <= lastCommandN) return false;

  commandSeen = true;
  lastCommandN = un;
  return true;
}

void rejectCommand(const __FlashStringHelper* reason) {
  Serial.print(F("CMD rejected ("));
  Serial.print(commandPort);
  Serial.print(F("): "));
  Serial.println(reason);
  lastTrigger = "CMD_REJECTED";
  sendTelemetry();
}

void handleCommand(const char* line) {
  if (!wellFormedCommand(line)) {
    rejectCommand(F("malformed line"));
    return;
  }
  if (!authenticCommand(line)) {
    rejectCommand(F("bad signature or stale"));
    return;
  }

  if (hasCommand(line, "UNLOCK")) {
    unsigned long milliseconds =
        (unsigned long)jsonNumber(line, "ms", 5000);

    if (milliseconds > 60000) {
      milliseconds = 60000;
    }

    const char* src = "DASHBOARD_UI";

    if (strstr(line, "\"src\":\"RFID_GUARDIAN\"")) {
      src = "RFID_GUARDIAN";
    }

    unlockFor(milliseconds, src);

  } else if (hasCommand(line, "LOCK")) {
    lockNow("DASHBOARD_UI");

  } else if (hasCommand(line, "LOCKDOWN")) {
    lockdown = jsonNumber(line, "val", 1) != 0;

    if (lockdown) {
      lockNow("LOCKDOWN");
    } else {
      lastTrigger = "LOCKDOWN_CLEAR";
      sendTelemetry();
    }
  }
}

// Moves received bytes into the line buffer without running anything, so it
// is safe to call while telemetry is being written. The MEGA's receive buffer
// holds only 64 bytes (under 6 ms at 115200 baud) and a signed UNLOCK is
// longer, so the ports must be emptied often.
void pumpPort(Stream& port, LineBuffer& line) {
  while (!line.ready && port.available()) {
    char c = (char)port.read();
    if (c == '\n') {
      if (line.length > 0 && !line.discard) {
        line.text[line.length] = '\0';
        line.ready = true;
      } else {
        line.length = 0;
        if (line.discard) line.dropped = true;
      }
      line.discard = false;
    } else if (line.discard || c == '\r') {
      // skip
    } else if (line.length < sizeof(line.text) - 1) {
      line.text[line.length++] = c;
    } else {
      line.length = 0;
      line.discard = true; // line too long: drop it up to its newline
    }
  }
}

void pumpSerial() {
  pumpPort(Serial1, serial1Line);
  pumpPort(Serial, usbLine);
}

void runLine(LineBuffer& line) {
  if (line.dropped) {
    line.dropped = false;
    commandPort = line.port;
    rejectCommand(F("line too long"));
  }
  if (!line.ready) return;
  char command[sizeof(line.text)];
  memcpy(command, line.text, line.length + 1);
  line.length = 0;
  line.ready = false;
  commandPort = line.port;
  handleCommand(command); // the buffer keeps filling while it replies
}

void readCommands() {
  pumpSerial();
  runLine(usbLine);
  runLine(serial1Line);
}

// Writes one line, still emptying the receive buffers while the transmit
// buffer is full (a telemetry line blocks for ~17 ms per port otherwise).
void writeLine(HardwareSerial& port, const String& text) {
  for (unsigned int i = 0; i < text.length(); i++) {
    while (port.availableForWrite() == 0) pumpSerial();
    port.write(text[i]);
  }
  while (port.availableForWrite() < 2) pumpSerial();
  port.write('\r');
  port.write('\n');
}

// Waits while emptying the serial buffers, so incoming commands are read
// every millisecond instead of once per loop.
void pollFor(unsigned long ms) {
  unsigned long start = millis();
  do {
    readCommands();
  } while (millis() - start < ms);
}

void checkRfid() {
  if (reader == nullptr) return;
  byte version = reader->PCD_ReadRegister(MFRC522::VersionReg);
  if (!validReaderVersion(version)) return;
  if (rfidCooldownUntil != 0 && (long)(millis() - rfidCooldownUntil) < 0) {
    return;
  }
  if (!reader->PICC_IsNewCardPresent()) return;
  if (!reader->PICC_ReadCardSerial()) {
    lastTrigger = "RFID_READ_FAILED";
    sendTelemetry();
    return;
  }

  latestRfid = "";
  for (byte i = 0; i < reader->uid.size; i++) {
    if (reader->uid.uidByte[i] < 16) latestRfid += '0';
    latestRfid += String(reader->uid.uidByte[i], HEX);
  }
  latestRfid.toUpperCase();

  // Finish with the card before reporting it: PICC_HaltA() waits ~25 ms for
  // an answer that never comes, and the Pi sends UNLOCK right after the
  // frame. A 70-byte command arriving during that wait overflowed the 64-byte
  // receive buffer and was lost.
  reader->PICC_HaltA();
  reader->PCD_StopCrypto1();
  rfidCooldownUntil = millis() + RFID_COOLDOWN_MS;
  Serial.println(F("RFID detected; relay remains under Raspberry Pi control"));

  lastTrigger = lockdown ? "RFID_BLOCKED" : "RFID_DETECTED";
  sendTelemetry();
  latestRfid = "NONE";
}

void checkGasEmergency() {
  if (latestGas < GAS_EMERGENCY_RAW) {
    if (gasLowCount < GAS_CONFIRMATIONS) gasLowCount++;
  } else {
    gasLowCount = 0;
  }

  if (gasLowCount >= GAS_CONFIRMATIONS &&
      (lastGasEvent == 0 ||
       (long)(millis() - lastGasEvent) >= (long)GAS_EVENT_COOLDOWN_MS)) {
    lastGasEvent = millis();
    Serial.println(F("GAS emergency reported; relay remains under Raspberry Pi control"));
    lastTrigger = "GAS_EMERGENCY";
    sendTelemetry();
  }
}

void setup() {
  Serial.begin(115200);
  Serial1.begin(115200);
  // Keep RX1 (D19) high when nothing drives it: a floating pin picks up
  // noise (e.g. from the relay) that arrives as garbage lines.
  pinMode(19, INPUT_PULLUP);
  dht.begin();

  pinMode(GAS_PIN, INPUT);
  pinMode(PIR_PIN, INPUT);
  pinMode(RELAY_PIN, OUTPUT);
  digitalWrite(RELAY_PIN, RELAY_OFF);

  SPI.begin();
  prepareRfidPins();
  initializeRfid();

  Serial.println(F("=== FULL SENSOR LINK: MEGA ==="));
  Serial.println(F("Telemetry + commands: USB Serial and Serial1 (TX1=D18 RX1=D19), 115200 baud"));
  Serial.println(F("GAS=A0 RELAY=A1 PIR=A3 DHT11=A4"));
  Serial.println(F("Relay starts LOCKED. The Raspberry Pi decides every unlock."));
  sendTelemetry();
}

void loop() {
  readCommands();

  int gasSum = 0;
  for (byte i = 0; i < 8; i++) {
    gasSum += analogRead(GAS_PIN);
    pollFor(2);
  }
  latestGas = gasSum / 8;
  latestPir = digitalRead(PIR_PIN);
  latestHumidity = dht.readHumidity();
  latestTemperature = dht.readTemperature();
  readCommands();

  checkRfid();
  checkGasEmergency();

  if (relayUnlocked && unlockUntil != 0 &&
      (long)(millis() - unlockUntil) >= 0) {
    lockNow("AUTO_TIMEOUT");
  }

  if (millis() - lastTelemetry >= TELEMETRY_INTERVAL_MS) {
    lastTelemetry = millis();
    sendTelemetry();
  }

  pollFor(25);
}
