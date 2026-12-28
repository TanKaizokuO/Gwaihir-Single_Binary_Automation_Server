# Runs every comparison case through real Huginn code and writes the results.
# Started by golden.sh inside a Huginn container with `rails runner`.
#
# Nothing of Huginn is changed. Each case runs in a database transaction that is
# rolled back afterwards, with the clock stopped at FROZEN.

require "active_support/testing/time_helpers"
require "fileutils"

CASES = ENV.fetch("CASES_DIR")
GOLDEN = ENV.fetch("GOLDEN_DIR")
FROZEN = Time.utc(2026, 3, 14, 15, 9, 26)

class GoldenRunner
  include ActiveSupport::Testing::TimeHelpers

  def run(kase)
    output = error = nil
    ActiveRecord::Base.transaction do
      travel_to(FROZEN) { output, error = send("run_#{kase.fetch('kind')}", kase) }
      raise ActiveRecord::Rollback
    end
    result = { "id" => kase["id"], "output" => output, "error" => error }
    result["output_before_storage"] = @before_storage unless @before_storage.nil? || @before_storage == output
    result
  ensure
    travel_back
  end

  private

  def user
    @user ||= User.find_by!(username: "gwaihir-p0")
  end

  def source_agent
    Agent.build_for_type("Agents::ManualEventAgent", user, name: "Case source").tap(&:save!)
  end

  def message_of(exception)
    clean("#{exception.class}: #{exception.message}")
  end

  # First line only, without memory addresses; the rest is a Ruby backtrace.
  def clean(text)
    text.to_s.lines.first.to_s.strip.gsub(/0x\h+/, "0x…").truncate(200)
  end

  # The template is rendered the way every agent renders an option for an event.
  def run_liquid(kase)
    options = kase["options"] || {}
    (options["credentials"] || {}).each { |name, value|
      user.user_credentials.create!(credential_name: name, credential_value: value)
    }
    agent = Agent.build_for_type("Agents::ManualEventAgent", user, name: "Case agent")
    agent.options = agent.options.merge(options.except("credentials"))
    agent.save!
    event = source_agent.create_event(payload: kase["context"] || {})
    # The same template on the event as it was before MySQL reordered its keys.
    @before_storage = agent.interpolate_string(kase.fetch("template"), event) rescue nil
    event = Event.find(event.id)
    [Agent.find(agent.id).interpolate_string(kase.fetch("template"), event), nil]
  rescue StandardError, SyntaxError => e
    [nil, message_of(e)]
  end

  def run_website(kase)
    run_agent("Agents::WebsiteAgent", kase)
  end

  def run_trigger(kase)
    run_agent("Agents::TriggerAgent", kase)
  end

  def run_agent(type, kase)
    agent = Agent.build_for_type(type, user, name: "Case agent")
    agent.options = kase.fetch("options")
    begin
      agent.save!
    rescue ActiveRecord::RecordInvalid => e
      return [[], message_of(e)]
    end

    (kase.dig("memory", "events") || []).each { |payload| agent.create_event(payload:) }
    last_id = agent.events.maximum(:id) || 0
    agent = Agent.find(agent.id)

    error = nil
    begin
      if kase["events"]
        source = source_agent
        events = kase["events"].map { |payload| source.create_event(payload:) }
        agent.receive(Event.where(id: events.map(&:id)).order(:id).to_a)
      else
        agent.check
      end
    rescue StandardError => e
      error = message_of(e)
    end
    error ||= AgentLog.where(agent_id: agent.id).where("level >= 4").order(:id).first&.then { |log| clean(log.message) }

    [Event.where(agent_id: agent.id).where("id > ?", last_id).order(:id).map(&:payload), error]
  end
end

user = User.find_or_initialize_by(username: "gwaihir-p0")
if user.new_record?
  user.assign_attributes(email: "phase0@example.test", password: "throwaway-password",
                         password_confirmation: "throwaway-password",
                         invitation_code: User::INVITATION_CODES.first, admin: true)
  user.save!
end

# Agent logs go to standard output; keep it readable.
real_stdout = $stdout
counts = Hash.new(0)
Dir[File.join(CASES, "{liquid,website,trigger}", "*.json")].sort.each do |path|
  kase = JSON.parse(File.read(path))
  $stdout = StringIO.new
  begin
    result = GoldenRunner.new.run(kase)
  ensure
    $stdout = real_stdout
  end
  target = File.join(GOLDEN, kase["kind"], "#{kase['id']}.json")
  FileUtils.mkdir_p(File.dirname(target))
  File.write(target, "#{JSON.pretty_generate(result)}\n")
  counts[kase["kind"]] += 1
end

gems = %w[liquid nokogiri janeway-jsonpath rails faraday typhoeus].to_h { |name| [name, Gem.loaded_specs[name]&.version.to_s] }
source = {
  "image" => ENV.fetch("IMAGE_REF"),
  "image_digest" => ENV.fetch("IMAGE_DIGEST"),
  "platform" => RUBY_PLATFORM,
  "huginn_version" => ENV.fetch("HUGINN_VERSION"),
  "huginn_commit" => ENV.fetch("HUGINN_COMMIT"),
  "ruby" => RUBY_VERSION,
  "gems" => gems,
  "libxml2" => Nokogiri::VERSION_INFO.dig("libxml", "loaded"),
  "database" => ActiveRecord::Base.connection.select_value("SELECT VERSION()"),
  "clock" => FROZEN.iso8601,
  "system_time_zone" => Time.now.zone,
  "rails_time_zone" => Time.zone.name,
  "generated_at" => Time.now.utc.iso8601,
  "cases" => counts
}
File.write(File.join(GOLDEN, "SOURCE.json"), "#{JSON.pretty_generate(source)}\n")
puts "golden: #{counts.inspect}"
