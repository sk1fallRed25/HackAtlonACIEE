#include <SPI.h>
#include <DHT.h>
#include <MFRC522.h>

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
const unsigned long RFID_UNLOCK_MS = 5000;
const unsigned long RFID_COOLDOWN_MS = 3000;
const unsigned long GAS_EVENT_COOLDOWN_MS = 10000;
const int GAS_EMERGENCY_RAW = 100;
const byte GAS_CONFIRMATIONS = 3;

// Use the same value in the Raspberry Pi environment.
const char SHARED_SECRET[] = "CHANGE_ME_RC522_SECRET";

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

int latestGas = 0;
int latestPir = 0;
float latestTemperature = NAN;
float latestHumidity = NAN;
String latestRfid = "NONE";
String lastTrigger = "INIT";

char commandLine[128];
byte commandLength = 0;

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

uint16_t keyedSignature(const String& body) {
  uint16_t value = 0x811C;
  for (const char* p = SHARED_SECRET; *p; p++) {
    value = fnv16Update(value, (byte)*p);
  }
  value = fnv16Update(value, '|');
  for (unsigned int i = 0; i < body.length(); i++) {
    value = fnv16Update(value, (byte)body[i]);
  }
  return value;
}

String floatText(float value) {
  if (isnan(value)) return "null";
  return String(value, 1);
}

void printHex4(uint16_t value) {
  const char* digits = "0123456789abcdef";
  Serial1.print(digits[(value >> 12) & 0x0F]);
  Serial1.print(digits[(value >> 8) & 0x0F]);
  Serial1.print(digits[(value >> 4) & 0x0F]);
  Serial1.print(digits[value & 0x0F]);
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

  Serial1.println(line);
  Serial.println(line);
}

void setRelay(bool unlocked, const char* trigger) {
  relayUnlocked = unlocked;
  digitalWrite(RELAY_PIN, unlocked ? RELAY_ON : RELAY_OFF);
  lastTrigger = trigger;
  unlockUntil = unlocked ? millis() + RFID_UNLOCK_MS : 0;
  sendTelemetry();
  Serial.print(F("RELAY physical state="));
  Serial.print(unlocked ? F("UNLOCKED") : F("LOCKED"));
  Serial.print(F(" trigger="));
  Serial.println(trigger);
}

void unlockFor(unsigned long milliseconds, const char* trigger) {
  if (lockdown && strcmp(trigger, "GAS_EMERGENCY") != 0) {
    lastTrigger = "LOCKDOWN_REJECT";
    sendTelemetry();
    Serial.println(F("UNLOCK rejected: lockdown is active"));
    return;
  }

  relayUnlocked = true;
  digitalWrite(RELAY_PIN, RELAY_ON);
  lastTrigger = trigger;
  unlockUntil = millis() + milliseconds;
  sendTelemetry();
  Serial.print(F("RELAY physical state=UNLOCKED trigger="));
  Serial.println(trigger);
}

void lockNow(const char* trigger) {
  relayUnlocked = false;
  digitalWrite(RELAY_PIN, RELAY_OFF);
  unlockUntil = 0;
  lastTrigger = trigger;
  sendTelemetry();
  Serial.print(F("RELAY physical state=LOCKED trigger="));
  Serial.println(trigger);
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

void handleCommand(const char* line) {
  if (hasCommand(line, "UNLOCK")) {
    unsigned long milliseconds = (unsigned long)jsonNumber(line, "ms", 5000);
    if (milliseconds > 60000) milliseconds = 60000;
    unlockFor(milliseconds, "DASHBOARD_UI");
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

void readCommands() {
  while (Serial1.available()) {
    char incoming = (char)Serial1.read();
    if (incoming == '\n') {
      commandLine[commandLength] = '\0';
      if (commandLength > 0) handleCommand(commandLine);
      commandLength = 0;
    } else if (incoming != '\r' && commandLength < sizeof(commandLine) - 1) {
      commandLine[commandLength++] = incoming;
    } else if (commandLength >= sizeof(commandLine) - 1) {
      commandLength = 0;
    }
  }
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

  lastTrigger = lockdown ? "RFID_BLOCKED" : "RFID_DETECTED";
  sendTelemetry();
  Serial.println(F("RFID detected; relay remains under Raspberry Pi control"));

  reader->PICC_HaltA();
  reader->PCD_StopCrypto1();
  rfidCooldownUntil = millis() + RFID_COOLDOWN_MS;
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
    lastTrigger = "GAS_EMERGENCY";
    sendTelemetry();
    Serial.println(F("GAS emergency reported; relay remains under Raspberry Pi control"));
  }
}

void setup() {
  Serial.begin(115200);
  Serial1.begin(115200);
  dht.begin();

  pinMode(GAS_PIN, INPUT);
  pinMode(PIR_PIN, INPUT);
  pinMode(RELAY_PIN, OUTPUT);
  digitalWrite(RELAY_PIN, RELAY_OFF);

  SPI.begin();
  prepareRfidPins();
  initializeRfid();

  Serial.println(F("=== FULL SENSOR LINK: MEGA / COM8 ==="));
  Serial.println(F("Telemetry: Serial1 TX1=D18 RX1=D19 at 115200 baud"));
  Serial.println(F("GAS=A0 RELAY=A1 PIR=A3 DHT11=A4"));
  Serial.println(F("Relay starts LOCKED. RFID and dashboard unlock for 5 seconds."));
  sendTelemetry();
}

void loop() {
  readCommands();

  int gasSum = 0;
  for (byte i = 0; i < 8; i++) {
    gasSum += analogRead(GAS_PIN);
    delay(2);
  }
  latestGas = gasSum / 8;
  latestPir = digitalRead(PIR_PIN);
  latestHumidity = dht.readHumidity();
  latestTemperature = dht.readTemperature();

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

  delay(25);
}

