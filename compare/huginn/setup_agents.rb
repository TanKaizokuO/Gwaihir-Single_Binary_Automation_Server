# Empties the Phase 0 database and imports one scenario with Huginn's importer.
# Run with `rails runner` inside gwaihir-p0-web:
#   setup_agents.rb SCENARIO_FILE [NUMBER_OF_STORED_EVENTS]

abort "This is not the Phase 0 database" unless ENV["DATABASE_HOST"] == "gwaihir-p0-mysql"

path, events = ARGV

[Delayed::Job, AgentLog, Event, Link, ControlLink, ScenarioMembership, Agent, Scenario].each { |model| model.unscoped.delete_all }

user = User.find_or_initialize_by(username: "gwaihir-p0")
if user.new_record?
  user.assign_attributes(email: "phase0@example.test", password: "throwaway-password",
                         password_confirmation: "throwaway-password",
                         invitation_code: User::INVITATION_CODES.first, admin: true)
  user.save!
end

import = ScenarioImport.new(data: File.read(path), do_import: "1")
import.set_user(user)
abort "Import failed: #{import.errors.full_messages.inspect}" unless import.valid? && import.import

count = events.to_i
if count.positive?
  agent = Agent.where(type: "Agents::WebsiteAgent").order(:id).first
  now = Time.now
  (1..count).each_slice(5_000) do |slice|
    Event.insert_all!(slice.map { |n|
      { user_id: user.id, agent_id: agent.id, created_at: now - n, updated_at: now - n, expires_at: now + 30.days,
        payload: { "served" => n.to_s, "title" => "Stored event #{n}", "text" => "x" * 200 } }
    })
  end
  agent.update_columns(events_count: count, last_event_at: now)
end

puts "agents: #{Agent.count}, links: #{Link.count}, events: #{Event.count}"
