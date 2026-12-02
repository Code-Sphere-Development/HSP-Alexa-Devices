# HSP-Alexa-Devices

HomeSphere-Plugin **Alexa Geräte** (ID `alexadevices`): bringt die Echo- und anderen Alexa-Geräte eines
Amazon-Kontos nach HomeSphere – ähnlich der Home-Assistant-Integration „Alexa Devices“.

> **Inoffiziell.** Das Plugin nutzt dieselbe nicht dokumentierte Web-Schnittstelle wie die Alexa-App. Amazon
> kann sie jederzeit ändern, Anmeldungen mit Captcha oder Zusatzprüfung verlangen oder das Konto bei
> auffälliger Nutzung zusätzlich absichern. Nutzung auf eigene Gefahr.

## Was es kann

Je Gerät:

| Fähigkeit | Typ | Hinweis |
|---|---|---|
| Online | Binärsensor (Konnektivität) | Zustand laut Amazon |
| Nicht stören | Schalter | lesen und setzen |
| Ansage sprechen | Auswahl | Jede Auswahl **und** jeder per Automation gesendete Text (`select_option` mit beliebigem Text, 1–500 Zeichen) wird gesprochen. Die Auswahlliste füllt die Konfiguration (`announcements`). |
| Signalton | Taste | spielt einen Klingelton |
| Lautstärke | Zahl 0–100 % | nur wenn Amazon eine Lautstärke meldet |
| Temperatur | Sensor | nur bei Geräten mit eingebautem Sensor, sofern Amazon ihn meldet |

Zusätzlich die Seitenaktion „Testansage“ auf der Übersichtsseite.
Ansagen laufen als schlichte Sprachausgabe; mit `as_announcement` als „Ankündigung“ mit Signalton.

## Hinzufügen

„Gerät hinzufügen“ → „Alexa-Geräte hinzufügen“: Land, E-Mail und Passwort des Amazon-Kontos eingeben, bei
Zwei-Faktor-Anmeldung den Code eingeben, dann die Geräte aus der Liste ankreuzen. Seriennummern muss
niemand kennen. Mehrere Konten sind möglich; weitere Geräte eines Kontos lassen sich später aus der Liste
nachtragen. Die Übersicht (Reihe „Alexa Geräte“) zeigt alle Geräte nach Namen sortiert mit „Entfernen“.

* Das **Passwort** wird nur für die Anmeldung verwendet – nicht gespeichert, nicht protokolliert, nicht
  zurückgegeben.
* Gespeichert wird ein langlebiges Zugriffs-Token der Geräte-Registrierung in
  `accounts.json` im Datenverzeichnis des Plugins (atomar geschrieben, Modus 0600). In Amazons
  Kontoverwaltung erscheint ein zusätzliches Gerät „HomeSphere“. Das Plugin meldet es beim Entfernen **nicht**
  ab; wer es loswerden will, löscht es dort selbst.
* Läuft das Token ab, werden die Geräte „nicht verfügbar“ (Grund: Anmeldung abgelaufen); dann über
  „Gerät hinzufügen“ neu anmelden.
* Captcha, Anmeldebestätigung (Alexa-App/E-Mail) und Identitätsprüfung kann das Plugin nicht lösen. Es meldet
  das verständlich; meist hilft eine einmalige Anmeldung im Browser im selben Netzwerk.

## Konfiguration

* `poll_seconds` – Abfrageintervall (30–3600, Standard 60). Amazon bietet keinen Push-Kanal.
* `announcements` – Texte für die Auswahl „Ansage sprechen“ (bis 20).
* `as_announcement` – als Ankündigung mit Signalton sprechen.

## Was geprüft ist und was nicht

**Geprüft** (Tests gegen lokale Fake-Server, `make check`): Anmeldung mit und ohne Code, falsches Passwort,
falscher Code, Captcha-/Bestätigungs-Seiten, Weiterleitung auf fremde Hosts wird abgelehnt, Registrierung mit
PKCE, Token → Cookies, Erneuerung der Sitzung, abgelaufenes Token, Amazon nicht erreichbar (eine Warnung je
Zustandswechsel), Befehle, Speicherung/Neustart, keine Geheimnisse in Logs/Ergebnissen, Sandbox-Regeln der Seite.

**Nicht gegen ein echtes Amazon-Konto getestet.** Aus dem Verständnis der Schnittstelle (der Bibliothek
`aioamazondevices` und der Alexa-App) nachgebaut, aber ungeprüft:

* die genauen Felder der Anmeldeseiten (Formularnamen `email`/`password`/`otpCode`, Erkennung von Captcha und
  Bestätigung), der `assoc_handle` je Land und die Registrierungsanfrage,
* der Cookie-Austausch (`/ap/exchangetoken/cookies`),
* Lautstärke (`allDeviceVolumes`, `np/command`), Signalton (`amzn_sfx_doorbell_chime_02`) und Temperatur
  (`/api/phoenix`, `/api/phoenix/state`) – bei Abweichungen fehlen diese Fähigkeiten einfach oder melden Fehler.

Erwarte, dass die Anmeldung beim ersten echten Versuch nachjustiert werden muss.

## Grenzen

* Kein Wecker/Timer, keine Musiksteuerung, keine Routinen, kein Sprechen an mehrere Geräte auf einmal.
* Gerätegruppen und Smart-Home-Geräte hinter Alexa werden nicht aufgeführt.
* Das Bedienen aus dem Alexa-Konto mit Kinder-/Gästeprofilen ist nicht vorgesehen.

## Docker

Das Plugin braucht nur ausgehendes HTTPS zu `*.amazon.<Land>`; kein Host-Netzwerk, keine Erkennung im LAN.

## Installieren

HomeSphere → Verwaltung → Erweiterungen → Plugins → „Von GitHub installieren“ (Release-Paket pro Tag `v<Version>`).

## Entwicklung

```
make build        # plugin/plugin-alexadevices
make test
make check SMARTHOME=/pfad/zu/smarthome   # Manifest prüfen (market pack)
make package SMARTHOME=...                # dist/*.tar.gz
```

`go.work` (nicht eingecheckt) bindet das SDK aus dem HomeSphere-Checkout per `replace` ein.
Abhängigkeit außer dem SDK: `golang.org/x/net/html` (BSD-3-Clause) zum Lesen der Anmeldeseiten.
